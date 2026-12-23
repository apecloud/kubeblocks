/*
Copyright (C) 2022-2026 ApeCloud Co., Ltd

This file is part of KubeBlocks project

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <http://www.gnu.org/licenses/>.
*/

package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

var _ = Describe("Reconfigure Exec results", func() {
	const template = "udf-reconfigure-cmpd-server.cnf"
	var action proto.Action
	var req proto.ActionRequest

	BeforeEach(func() {
		action = proto.Action{Name: template, Exec: &proto.ExecAction{Commands: []string{"sh", "-c"}}}
		req = proto.ActionRequest{Arguments: [][]string{{"sql_mode", "private-value"}}}
	})

	run := func(script string) proto.ActionResponse {
		GinkgoHelper()
		action.Exec.Args = []string{script, "--"}
		req.Action = action.Name
		svc, err := newActionService(logr.Discard(), []proto.Action{action})
		Expect(err).NotTo(HaveOccurred())
		request := func() proto.ActionResponse {
			GinkgoHelper()
			payload, err := json.Marshal(req)
			Expect(err).NotTo(HaveOccurred())
			data, err := svc.HandleRequest(ctx, payload)
			Expect(err).NotTo(HaveOccurred())
			var rsp proto.ActionResponse
			Expect(json.Unmarshal(data, &rsp)).To(Succeed())
			return rsp
		}
		rsp := request()
		if action.NonBlocking {
			Expect(rsp.Error).To(Equal("inProgress"))
			req.Query = true
			Eventually(func() string {
				rsp = request()
				return rsp.Error
			}, 5*time.Second).ShouldNot(Equal("inProgress"))
		}
		return rsp
	}

	DescribeTable("classifies only normal exits in the reserved range as rejection", func(code int, result string) {
		rsp := run(fmt.Sprintf("echo diagnostic >&2; exit %d", code))
		Expect(rsp.Error).To(Equal(result))
		if code == 0 {
			Expect(rsp.Message).To(BeEmpty())
		} else {
			Expect(rsp.Message).To(Equal("sql_mode: diagnostic"))
		}
	},
		Entry("success", 0, ""),
		Entry("unknown", 1, "unknown"),
		Entry("below", 111, "unknown"),
		Entry("first", 112, "failed"),
		Entry("last", 119, "failed"),
		Entry("above", 120, "unknown"),
		Entry("script timeout", 124, "unknown"),
		Entry("maximum", 255, "unknown"),
	)

	It("keeps addon diagnostics on abnormal termination", func() {
		rsp := run("echo disconnected >&2; kill -TERM $$")
		Expect(rsp.Error).To(Equal("unknown"))
		Expect(rsp.Message).To(Equal("sql_mode: disconnected"))
	})

	It("does not expose the executable path on start failure", func() {
		action.Exec.Commands = []string{"/nonexistent/private-command"}
		rsp := run("")
		Expect(rsp.Error).To(Equal("unknown"))
		Expect(rsp.Message).To(Equal("sql_mode: Action outcome is unknown"))
	})

	It("does not infer a key from fixed command arguments or arbitrary overrides", func() {
		action.Name = "reconfigure"
		req.Arguments = nil
		Expect(run("exit 112").Message).To(Equal("Action rejected"))
		req.Arguments = [][]string{{"private-arg"}}
		Expect(run("exit 1").Message).To(Equal("Action outcome is unknown"))
		action.Name = "udf-reconfigure-user-server.cnf"
		rsp := run("echo rejected >&2; exit 112")
		Expect(rsp.Error).To(Equal("failed"))
		Expect(rsp.Message).To(Equal("rejected"))
	})

	It("bounds the diagnostic at a UTF-8 boundary", func() {
		const symbol = "\U0001F6AB"
		rsp := run("echo " + strings.Repeat(symbol, 512) + " >&2; exit 1")
		Expect(rsp.Message).To(HavePrefix("sql_mode: " + symbol))
		Expect(rsp.Message).To(HaveSuffix("..."))
		Expect(len(rsp.Message)).To(BeNumerically("<=", 1024))
		Expect(utf8.ValidString(rsp.Message)).To(BeTrue())
		Expect(rsp.Message).NotTo(ContainSubstring("\uFFFD"))
	})

	It("keeps the ordinary action contract for lookalike names", func() {
		action.Name = "udf-reconfigure-backup"
		rsp := run("exit 1")
		Expect(rsp.Error).To(Equal("failed"))
		Expect(rsp.Message).To(Equal("exit code: 1: failed"))
	})

	It("checks file preconditions before invoking Exec", func() {
		req.Parameters = map[string]string{configFilesCreated: filepath.Join(GinkgoT().TempDir(), "missing")}
		Expect(run("exit 112").Error).To(Equal("preconditionFailed"))
	})

	It("does not expose filesystem errors that encode as unknown", func() {
		req.Parameters = map[string]string{configFilesCreated: strings.Repeat("private-path", 100)}
		rsp := run("exit 112")
		Expect(rsp.Error).To(Equal("unknown"))
		Expect(rsp.Message).To(Equal("Action outcome is unknown"))
	})

	DescribeTable("uses the last attempt for the current key", func(first, last int, result string, async bool) {
		trace := filepath.Join(GinkgoT().TempDir(), "calls")
		req.Parameters = map[string]string{"TRACE": trace}
		req.Arguments = [][]string{{"connect_timeout", ""}, {"sql_mode"}, {"time_zone", "private"}}
		action.NonBlocking = async
		action.RetryPolicy = &proto.RetryPolicy{MaxRetries: 1}
		rsp := run(fmt.Sprintf(`
			echo "$1:$#" >> "$TRACE"
			case "$1" in
			connect_timeout) echo prior-output; echo prior-error >&2; exit 0 ;;
			sql_mode)
				if [ ! -f "$TRACE.retry" ]; then
					touch "$TRACE.retry"; echo first >&2; exit %d
				fi
				echo final >&2; exit %d ;;
			time_zone) echo next ;;
			esac`, first, last))
		Expect(rsp.Error).To(Equal(result))
		expected := "connect_timeout:2\nsql_mode:1\nsql_mode:1\n"
		if last == 0 {
			expected += "time_zone:2\n"
			Expect(rsp.Message).To(BeEmpty())
			Expect(string(rsp.Output)).To(Equal("prior-output\nnext\n"))
		} else {
			Expect(rsp.Message).To(Equal("sql_mode: final"))
			Expect(rsp.Output).To(BeEmpty())
		}
		data, err := os.ReadFile(trace)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal(expected))
	},
		Entry("unknown then success continues", 1, 0, "", false),
		Entry("unknown then rejected stops", 1, 112, "failed", false),
		Entry("rejected then unknown stops", 112, 1, "unknown", false),
		Entry("query returns the terminal rejection", 1, 112, "failed", true),
	)

	It("uses a safe default when only the first attempt has a diagnostic", func() {
		req.Parameters = map[string]string{"MARKER": filepath.Join(GinkgoT().TempDir(), "retry")}
		action.RetryPolicy = &proto.RetryPolicy{MaxRetries: 1}
		rsp := run(`
			if [ -f "$MARKER" ]; then exit 1; fi
			touch "$MARKER"; echo previous >&2; exit 112`)
		Expect(rsp.Error).To(Equal("unknown"))
		Expect(rsp.Message).To(Equal("sql_mode: Action outcome is unknown"))
	})

	DescribeTable("preserves timeouts", func(async bool) {
		action.NonBlocking = async
		action.TimeoutSeconds = 1
		rsp := run("echo pending >&2; sleep 10")
		Expect(rsp.Error).To(Equal("timedOut"))
		Expect(rsp.Message).To(Equal("sql_mode: pending"))
	}, Entry("blocking", false), Entry("query", true))

	It("does not report a previous rejection after timeout during retry backoff", func() {
		action.NonBlocking = true
		action.TimeoutSeconds = 1
		action.RetryPolicy = &proto.RetryPolicy{MaxRetries: 1, RetryInterval: 10 * time.Second}
		rsp := run("echo previous >&2; exit 112")
		Expect(rsp.Error).To(Equal("timedOut"))
		Expect(rsp.Message).To(Equal("sql_mode: Action timed out"))
	})
})
