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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

var _ = Describe("reconfigure", func() {
	Context("reconfigure", func() {
		var (
			localFile = "log.conf"
		)

		createFile := func() (string, string) {
			f, err1 := os.Create(localFile)
			Expect(err1).Should(BeNil())
			str := fmt.Sprintf("%s - d21afb29f88140d502f6957b4d5f8379", time.Now().String())
			cnt, err2 := f.WriteString(str)
			Expect(err2).Should(BeNil())
			Expect(cnt).Should(Equal(len(str)))
			Expect(f.Close()).Should(BeNil())

			return localFile, fmt.Sprintf("%x", sha256.Sum256([]byte(str)))
		}

		removeFile := func() {
			Expect(os.Remove(localFile)).Should(BeNil())
		}

		It("not a reconfigure request", func() {
			req := &proto.ActionRequest{
				Action: "switchover",
			}
			err := checkReconfigure(ctx, req)
			Expect(err).Should(BeNil())
		})

		It("empty parameter", func() {
			req := &proto.ActionRequest{
				Action:     "reconfigure",
				Parameters: map[string]string{},
			}
			err := checkReconfigure(ctx, req)
			Expect(err).Should(BeNil())
		})

		It("bad request", func() {
			req := &proto.ActionRequest{
				Action: "reconfigure",
				Parameters: map[string]string{
					configFilesUpdated: "log.conf",
				},
			}
			err := checkReconfigure(ctx, req)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrBadRequest)).Should(BeTrue())
		})

		It("checks created and removed files", func() {
			file, _ := createFile()
			defer removeFile()

			req := &proto.ActionRequest{
				Action: "udf-reconfigure",
				Parameters: map[string]string{
					configFilesCreated: file,
				},
			}
			Expect(checkReconfigure(ctx, req)).Should(Succeed())

			req.Parameters = map[string]string{
				configFilesCreated: file + ".missing",
			}
			err := checkReconfigure(ctx, req)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrPreconditionFailed)).Should(BeTrue())

			req.Parameters = map[string]string{
				configFilesRemoved: file + ".missing",
			}
			Expect(checkReconfigure(ctx, req)).Should(Succeed())

			req.Parameters = map[string]string{
				configFilesRemoved: file,
			}
			err = checkReconfigure(ctx, req)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrPreconditionFailed)).Should(BeTrue())
		})

		It("check failed", func() {
			file, checksum := createFile()
			defer removeFile()

			req := &proto.ActionRequest{
				Action: "reconfigure",
				Parameters: map[string]string{
					configFilesUpdated: fmt.Sprintf("%s:%s++", file, checksum),
				},
			}
			err := checkReconfigure(ctx, req)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrPreconditionFailed)).Should(BeTrue())
		})

		It("ok", func() {
			file, checksum := createFile()
			defer removeFile()

			req := &proto.ActionRequest{
				Action: "reconfigure",
				Parameters: map[string]string{
					configFilesUpdated: fmt.Sprintf("%s:%s", file, checksum),
				},
			}
			err := checkReconfigure(ctx, req)
			Expect(err).Should(BeNil())
		})
	})

	Context("exec results", func() {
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
				Expect(rsp.Message).To(Equal("diagnostic"))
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
			Expect(rsp.Message).To(Equal("disconnected"))
		})

		It("does not expose the executable path on start failure", func() {
			action.Exec.Commands = []string{"/nonexistent/private-command"}
			rsp := run("")
			Expect(rsp.Error).To(Equal("unknown"))
			Expect(rsp.Message).To(Equal("Action outcome is unknown"))
		})

		DescribeTable("never derives diagnostics from runtime arguments", func(name string) {
			action.Name = name
			for _, args := range [][][]string{nil, {{"example-value"}}, {{"example-value", "private-value"}}} {
				req.Arguments = args
				rsp := run("echo rejected >&2; exit 112")
				Expect(rsp.Error).To(Equal("failed"))
				Expect(rsp.Message).To(Equal("rejected"))
				Expect(run("exit 112").Message).To(Equal("Action rejected"))
			}
		},
			Entry("template", template),
			Entry("lifecycle", "reconfigure"),
			Entry("custom override", "udf-reconfigure-user-server.cnf"),
		)

		It("preserves a key supplied by the action itself exactly once", func() {
			rsp := run("echo 'sql_mode: rejected' >&2; exit 112")
			Expect(rsp.Message).To(Equal("sql_mode: rejected"))
		})

		It("bounds the diagnostic at a UTF-8 boundary", func() {
			const symbol = "\U0001F6AB"
			rsp := run("echo " + strings.Repeat(symbol, 512) + " >&2; exit 1")
			Expect(rsp.Message).To(Equal(strings.Repeat(symbol, 255) + "..."))
		})

		DescribeTable("uses the same UDF prefix for file checks and Exec results", func(name string) {
			action.Name = name
			req.Parameters = map[string]string{configFilesCreated: filepath.Join(GinkgoT().TempDir(), "missing")}
			Expect(run("exit 1").Error).To(Equal("preconditionFailed"))

			req.Parameters = nil
			Expect(run("exit 1").Error).To(Equal("unknown"))
		},
			Entry("bare prefix", "udf-reconfigure"),
			Entry("legacy template", "udf-reconfigure-server.conf"),
			Entry("custom action", "udf-reconfigure-backup"),
		)

		It("requires an exact match for the non-UDF action", func() {
			action.Name = "reconfigure-backup"
			req.Parameters = map[string]string{configFilesCreated: filepath.Join(GinkgoT().TempDir(), "missing")}
			rsp := run("exit 1")
			Expect(rsp.Error).To(Equal("failed"))
			Expect(rsp.Message).To(Equal("exit code: 1: failed"))
		})

		It("returns the terminal diagnostic even if a file precondition changes before the query", func() {
			action.NonBlocking = true
			marker := filepath.Join(GinkgoT().TempDir(), "marker")
			req.Parameters = map[string]string{configFilesRemoved: marker}
			rsp := run(`touch "$KB_CONFIG_FILES_REMOVED" && echo rejected >&2; exit 112`)
			Expect(marker).To(BeAnExistingFile())
			Expect(rsp.Error).To(Equal("failed"))
			Expect(rsp.Message).To(Equal("rejected"))
		})

		It("keeps the ordinary non-blocking timeout message", func() {
			action.Name = "backup"
			action.NonBlocking = true
			action.TimeoutSeconds = 1
			rsp := run("echo pending >&2; sleep 10")
			Expect(rsp.Error).To(Equal("timedOut"))
			Expect(rsp.Message).To(Equal(proto.ErrTimedOut.Error()))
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
				Expect(rsp.Message).To(Equal("final"))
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
			Expect(rsp.Message).To(Equal("Action outcome is unknown"))
		})

		DescribeTable("preserves timeouts", func(async bool) {
			action.NonBlocking = async
			action.TimeoutSeconds = 1
			rsp := run("echo pending >&2; sleep 10")
			Expect(rsp.Error).To(Equal("timedOut"))
			Expect(rsp.Message).To(Equal("pending"))
		}, Entry("blocking", false), Entry("query", true))

		It("does not report a previous rejection after timeout during retry backoff", func() {
			action.NonBlocking = true
			action.TimeoutSeconds = 1
			action.RetryPolicy = &proto.RetryPolicy{MaxRetries: 1, RetryInterval: 10 * time.Second}
			rsp := run("echo previous >&2; exit 112")
			Expect(rsp.Error).To(Equal("timedOut"))
			Expect(rsp.Message).To(Equal("Action timed out"))
		})
	})
})
