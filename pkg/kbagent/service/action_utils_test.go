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
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhump/protoreflect/desc/protoparse"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

var _ = Describe("action utils", func() {
	wait := func(errChan chan error) {
		Expect(errChan).ShouldNot(BeNil())
		err, ok := <-errChan
		Expect(ok).Should(BeTrue())
		Expect(err).Should(BeNil())
	}

	waitError := func(errChan chan error) error {
		Expect(errChan).ShouldNot(BeNil())
		err, ok := <-errChan
		Expect(ok).Should(BeTrue())
		return err
	}

	Context("exec", func() {
		It("x - ok", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n simple"},
				},
			}
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).Should(BeNil())

			wait(execErrorChan)
		})

		It("x - stdout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n stdout"},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(execErrorChan)
			Expect(stdoutBuf.String()).Should(Equal("stdout"))
		})

		It("x - stderr", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n stderr >&2"},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			stderrBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, stderrBuf)
			Expect(err).Should(BeNil())

			wait(execErrorChan)
			Expect(stdoutBuf.String()).Should(HaveLen(0))
			Expect(stderrBuf.String()).Should(Equal("stderr"))
		})

		It("x - stdin", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "xargs echo -n"},
				},
			}
			stdinBuf := bytes.NewBuffer([]byte{'s', 't', 'd', 'i', 'n'})
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, stdinBuf, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(execErrorChan)
			Expect(stdoutBuf.String()).Should(Equal("stdin"))
		})

		It("x - parameters", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n $PARAM"},
				},
			}
			parameters := map[string]string{
				"PARAM":   "parameters",
				"useless": "useless",
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			execErrorChan, err := nonBlockingCallActionX(ctx, action, parameters, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(execErrorChan)
			Expect(stdoutBuf.String()).Should(Equal("parameters"))
		})

		It("x - timeout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "sleep 3"},
				},
			}
			timeout := int32(1)
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, &timeout, nil, nil, nil)
			Expect(err).Should(BeNil())

			err = waitError(execErrorChan)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
		})

		It("kills the exec process group on timeout", func() {
			dir, err := os.MkdirTemp("", "kbagent-process-group-*")
			Expect(err).ShouldNot(HaveOccurred())
			DeferCleanup(os.RemoveAll, dir)
			childMarker := filepath.Join(dir, "child-finished")
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{
						"/bin/bash", "-c", `(sleep 1; touch "$0") & wait`, childMarker,
					},
				},
			}
			callCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			timeout := int32(-1)
			execErrorChan, err := nonBlockingCallActionX(callCtx, action, nil, nil, &timeout, nil, nil, nil)
			Expect(err).ShouldNot(HaveOccurred())

			err = waitError(execErrorChan)
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
			Consistently(func() bool {
				_, statErr := os.Stat(childMarker)
				return statErr == nil
			}, 1200*time.Millisecond, 50*time.Millisecond).Should(BeFalse())
		})

		It("times out when a background child outlives the exec command", func() {
			childMarker := filepath.Join(GinkgoT().TempDir(), "child-finished")
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{
						"/bin/bash", "-c", `(sleep 3; touch "$0") & echo -n done`, childMarker,
					},
				},
			}
			timeout := int32(1)
			start := time.Now()
			_, err := blockingCallAction(ctx, action, nil, nil, &timeout)
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
			Expect(time.Since(start)).Should(BeNumerically("<", 2500*time.Millisecond))
			Consistently(func() bool {
				_, statErr := os.Stat(childMarker)
				return statErr == nil
			}, 2500*time.Millisecond, 50*time.Millisecond).Should(BeFalse())
		})

		It("x - timeout and stdout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "sleep 3 && echo -n timeout"},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			timeout := int32(1)
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, &timeout, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			err = waitError(execErrorChan)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
			Expect(stdoutBuf.String()).Should(HaveLen(0))
		})

		It("x - stdout and timeout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n timeout && sleep 3"},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			timeout := int32(1)
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, &timeout, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			err = waitError(execErrorChan)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
			Expect(stdoutBuf.String()).Should(Equal("timeout"))
		})

		It("x - fail", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "command-not-exist"},
				},
			}
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).Should(BeNil())

			err = waitError(execErrorChan)
			Expect(err).ShouldNot(BeNil())
			var exitErr *exec.ExitError
			Expect(errors.As(err, &exitErr)).Should(BeTrue())
		})

		It("x - fail with stderr writer", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "command-not-found"},
				},
			}
			stderrBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			execErrorChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, stderrBuf)
			Expect(err).Should(BeNil())

			err = waitError(execErrorChan)
			Expect(err).ShouldNot(BeNil())
			var exitErr *exec.ExitError
			Expect(errors.As(err, &exitErr)).Should(BeTrue())
			Expect(stderrBuf.String()).Should(ContainSubstring("command not found"))
		})

		It("non-blocking - ok", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n ok"},
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("ok")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - parameters", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n $PARAM"},
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			resultChan, err := nonBlockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("parameters")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - fail", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "command-not-found"},
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).ShouldNot(BeNil())
			var exitErr *exec.ExitError
			Expect(errors.As(result.err, &exitErr)).Should(BeTrue())
			Expect(result.stdout.Bytes()).Should(HaveLen(0))
			Expect(result.stderr.Bytes()).Should(ContainSubstring("command not found"))
		})

		It("non-blocking - timeout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "sleep 3"},
				},
			}
			timeout := int32(1)
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, &timeout)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).ShouldNot(BeNil())
			Expect(errors.Is(result.err, proto.ErrTimedOut)).Should(BeTrue())
			Expect(result.stdout.Bytes()).Should(HaveLen(0))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("blocking - ok", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n ok"},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("ok")))
		})

		It("blocking - parameters", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "echo -n $PARAM"},
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			output, err := blockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("parameters")))
		})

		It("blocking - runtime arguments are appended after static args and not injected as env", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", `printf "%s:%s:%s:%s" "$0" "$1" "$2" "${ARG_ONLY:-unset}"`},
					Args:     []string{"static"},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, []string{"ARG_ONLY", "value"}, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("static:ARG_ONLY:value:unset")))
		})

		It("blocking - runtime argument groups execute once per group", func() {
			f, err := os.CreateTemp("", "kbagent-args-*")
			Expect(err).Should(BeNil())
			path := f.Name()
			Expect(f.Close()).Should(Succeed())
			defer os.Remove(path)

			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", `printf "%s:%s=%s\n" "$1" "$2" "$3" >> "$0"`, path},
					Args:     []string{"static"},
				},
			}
			_, err = callActionWithRetry(ctx, action, nil, [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}, nil, nil)
			Expect(err).Should(BeNil())

			content, err := os.ReadFile(path)
			Expect(err).Should(BeNil())
			Expect(string(content)).Should(Equal("static:maxmemory=1gb\nstatic:timeout=30\n"))
		})

		It("blocking - runtime argument group output is aggregated in order", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", `printf "%s=%s\n" "$1" "$2"`, "--"},
				},
			}
			output, err := callActionWithRetry(ctx, action, nil, [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("maxmemory=1gb\ntimeout=30\n")))
		})

		It("blocking - fail", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "command-not-found"},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrFailed)).Should(BeTrue())
			Expect(err.Error()).Should(ContainSubstring("command not found"))
			Expect(output).Should(BeNil())
		})

		It("blocking - timeout", func() {
			action := &proto.Action{
				Exec: &proto.ExecAction{
					Commands: []string{"/bin/bash", "-c", "sleep 3"},
				},
			}
			timeout := int32(1)
			output, err := blockingCallAction(ctx, action, nil, nil, &timeout)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrTimedOut)).Should(BeTrue())
			Expect(output).Should(BeNil())
		})
	})

	Context("http", func() {
		var (
			server *httptest.Server
			port   string
		)

		BeforeEach(func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("statusCode") != "" {
					statusCode, _ := strconv.Atoi(r.Header.Get("statusCode"))
					w.WriteHeader(statusCode)
				}
				body, _ := io.ReadAll(r.Body)
				if len(body) > 0 {
					_, _ = w.Write(body)
				}
			}))
			url, _ := url.Parse(server.URL)
			_, port, _ = net.SplitHostPort(url.Host)
		})

		AfterEach(func() {
			server.Close()
		})

		It("x - ok", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
				},
			}
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
		})

		It("executes an HTTP Action through the non-blocking service", func() {
			svc, err := newActionService(logr.Discard(), []proto.Action{{
				Name:        "http",
				NonBlocking: true,
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "http-result",
				},
			}})
			Expect(err).ShouldNot(HaveOccurred())

			req := &proto.ActionRequest{Action: "http"}
			_, err = svc.handleRequest(ctx, req)
			Expect(errors.Is(err, proto.ErrInProgress)).Should(BeTrue())
			req.Query = true
			Eventually(func() string {
				output, callErr := svc.handleRequest(ctx, req)
				if callErr != nil {
					return callErr.Error()
				}
				return string(output)
			}).Should(Equal("http-result"))
		})

		It("x - stdout", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "stdout",
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
			Expect(stdoutBuf.String()).Should(Equal("stdout"))
		})

		It("x - stderr", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "stderr",
					Headers: []proto.HTTPHeader{
						{
							Name:  "statusCode",
							Value: strconv.Itoa(http.StatusInternalServerError),
						},
					},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			stderrBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, stderrBuf)
			Expect(err).Should(BeNil())

			err = waitError(errChan)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrFailed)).Should(BeTrue())
			Expect(stdoutBuf.String()).Should(HaveLen(0))
			Expect(stderrBuf.String()).Should(Equal("stderr"))
		})

		It("x - parameters", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "{{ .PARAM }}",
				},
			}
			parameters := map[string]string{
				"PARAM":   "parameters",
				"useless": "useless",
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, parameters, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
			Expect(stdoutBuf.String()).Should(Equal("parameters"))
		})

		It("non-blocking - ok", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "ok",
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("ok")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - parameters", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "{{ .PARAM }}",
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			resultChan, err := nonBlockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("parameters")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - fail", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "internal server error",
					Headers: []proto.HTTPHeader{
						{
							Name:  "statusCode",
							Value: strconv.Itoa(http.StatusInternalServerError),
						},
					},
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).ShouldNot(BeNil())
			Expect(errors.Is(result.err, proto.ErrFailed)).Should(BeTrue())
			Expect(result.stdout.Bytes()).Should(HaveLen(0))
			Expect(result.stderr.Bytes()).Should(ContainSubstring("internal server error"))
		})

		It("blocking - ok", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "ok",
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("ok")))
		})

		It("rejects runtime arguments", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
				},
			}
			_, err := nonBlockingCallActionX(ctx, action, nil, []string{"a", "b"}, nil, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrBadRequest)).Should(BeTrue())
		})

		It("blocking - parameters", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "{{ .PARAM }}",
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			output, err := blockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("parameters")))
		})

		It("blocking - fail", func() {
			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Path: "/echo",
					Body: "internal server error",
					Headers: []proto.HTTPHeader{
						{
							Name:  "statusCode",
							Value: strconv.Itoa(http.StatusInternalServerError),
						},
					},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrFailed)).Should(BeTrue())
			Expect(err.Error()).Should(ContainSubstring("internal server error"))
			Expect(output).Should(BeNil())
		})

		It("returns template and URL construction errors before issuing requests", func() {
			method, url := httpActionMethodNURL(&proto.HTTPAction{Port: "3501"})
			Expect(method).Should(Equal(defaultHTTPMethod))
			Expect(url).Should(Equal("HTTP://127.0.0.1:3501/"))

			action := &proto.Action{
				HTTP: &proto.HTTPAction{
					Port: port,
					Body: "{{ .missing }}",
				},
			}
			_, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())

			action.HTTP.Body = ""
			action.HTTP.Headers = []proto.HTTPHeader{{Name: "x-test", Value: "{{ .missing }}"}}
			_, err = nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())

			action.HTTP.Headers = nil
			action.HTTP.Method = " bad method"
			_, err = nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
		})
	})

	Context("grpc", func() {
		const (
			protoFilename = "echo.proto"
			protoData     = `
package test;

service EchoService {
  rpc Echo (EchoRequest) returns (EchoResponse);
}

message EchoRequest {
  optional bool success = 1;
  optional string message = 2;
}

message EchoResponse {
  optional string status  = 1;
  optional string message = 2;
}
`
		)
		var (
			host, port string
			cleanup    func()
		)

		startDynamicGRPCServer := func(filename, src string) (host, port string, cleanup func()) {
			// parse the proto
			parser := &protoparse.Parser{
				Accessor: func(name string) (io.ReadCloser, error) {
					if name == filename {
						return io.NopCloser(strings.NewReader(src)), nil
					}
					return nil, fmt.Errorf("unexpected proto import: %s", name)
				},
			}
			files, err := parser.ParseFiles(filename)
			Expect(err).NotTo(HaveOccurred(), "failed to parse proto")
			Expect(files).To(HaveLen(1), fmt.Sprintf("expect 1 file descriptor, got %d", len(files)))

			fd := files[0]
			fdp := fd.AsFileDescriptorProto()
			fileset := &descriptorpb.FileDescriptorSet{
				File: []*descriptorpb.FileDescriptorProto{fdp},
			}
			gfiles, err := protodesc.NewFiles(fileset)
			Expect(err).NotTo(HaveOccurred(), "protodesc.NewFiles failed")
			// ignore registration conflict
			_ = os.Setenv("GOLANG_PROTOBUF_REGISTRATION_CONFLICT", "ignore")
			gfiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
				_ = protoregistry.GlobalFiles.RegisterFile(fd)
				return true
			})

			services := fd.GetServices()
			Expect(services).To(HaveLen(1), "no service found in proto")

			svc := services[0]
			Expect(svc.GetFile().GetPackage()).Should(Equal("test"))
			Expect(svc.GetName()).Should(Equal("EchoService"))

			method := svc.FindMethodByName("Echo")
			Expect(method).ShouldNot(BeNil(), "method Echo not found")

			fullName := protoreflect.FullName(fmt.Sprintf("%s.%s", svc.GetFile().GetPackage(), svc.GetName()))
			d, err := protoregistry.GlobalFiles.FindDescriptorByName(fullName)
			Expect(err).ShouldNot(HaveOccurred(), fmt.Sprintf("FindDescriptorByName(%s) failed", fullName))

			svcDesc := d.(protoreflect.ServiceDescriptor)
			mDesc := svcDesc.Methods().ByName("Echo")
			Expect(mDesc).ShouldNot(BeNil(), "method Echo not found via protoregistry")

			inDesc := mDesc.Input()
			outDesc := mDesc.Output()
			unaryHandler := func(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
				in := dynamicpb.NewMessage(inDesc)
				if err := dec(in); err != nil {
					return nil, err
				}
				successField := inDesc.Fields().ByName("success")
				reqSuccess := in.Get(successField).Bool()
				msgField := inDesc.Fields().ByName("message")
				reqMsg := in.Get(msgField).String()

				out := dynamicpb.NewMessage(outDesc)
				statusField := outDesc.Fields().ByName("status")
				messageField := outDesc.Fields().ByName("message")

				if reqSuccess {
					out.Set(statusField, protoreflect.ValueOfString(""))
					out.Set(messageField, protoreflect.ValueOfString(reqMsg))
				} else {
					out.Set(statusField, protoreflect.ValueOfString("error"))
					out.Set(messageField, protoreflect.ValueOfString(reqMsg))
				}
				return out, nil
			}

			gsd := &grpc.ServiceDesc{
				ServiceName: string(fullName), // "test.EchoService"
				HandlerType: (*interface{})(nil),
				Methods: []grpc.MethodDesc{
					{
						MethodName: "Echo",
						Handler:    unaryHandler,
					},
				},
				Streams:  []grpc.StreamDesc{},
				Metadata: fd.GetName(), // "echo.proto"
			}

			l, err := net.Listen("tcp", "127.0.0.1:0")
			Expect(err).Should(BeNil(), "failed to listen")

			s := grpc.NewServer()
			s.RegisterService(gsd, nil)
			reflection.Register(s)

			go func() {
				if err := s.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
					panic(err)
				}
			}()

			h, p, _ := net.SplitHostPort(l.Addr().String())
			return h, p, func() {
				s.Stop()
				_ = l.Close()
				_ = fdp
			}
		}

		BeforeEach(func() {
			host, port, cleanup = startDynamicGRPCServer(protoFilename, protoData)
		})

		AfterEach(func() {
			cleanup()
		})

		It("x - ok", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "ok",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, nil, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
		})

		It("executes a gRPC Action through the non-blocking service", func() {
			svc, err := newActionService(logr.Discard(), []proto.Action{{
				Name:        "grpc",
				NonBlocking: true,
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "grpc-result",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}})
			Expect(err).ShouldNot(HaveOccurred())

			req := &proto.ActionRequest{Action: "grpc"}
			_, err = svc.handleRequest(ctx, req)
			Expect(errors.Is(err, proto.ErrInProgress)).Should(BeTrue())
			req.Query = true
			Eventually(func() string {
				output, callErr := svc.handleRequest(ctx, req)
				if callErr != nil {
					return callErr.Error()
				}
				return string(output)
			}).Should(Equal("grpc-result"))
		})

		It("x - stdout", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "stdout",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
			Expect(stdoutBuf.String()).Should(Equal("stdout"))
		})

		It("x - stderr", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "false",
						"message": "stderr",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			stderrBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, nil, nil, nil, nil, stdoutBuf, stderrBuf)
			Expect(err).Should(BeNil())

			err = waitError(errChan)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrFailed)).Should(BeTrue())
			Expect(stdoutBuf.String()).Should(HaveLen(0))
			Expect(stderrBuf.String()).Should(Equal("stderr"))
		})

		It("x - parameters", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "{{ .PARAM }}",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			parameters := map[string]string{
				"PARAM":   "parameters",
				"useless": "useless",
			}
			stdoutBuf := bytes.NewBuffer(make([]byte, 0, defaultBufferSize))
			errChan, err := nonBlockingCallActionX(ctx, action, parameters, nil, nil, nil, stdoutBuf, nil)
			Expect(err).Should(BeNil())

			wait(errChan)
			Expect(stdoutBuf.String()).Should(Equal("parameters"))
		})

		It("non-blocking - ok", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "ok",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("ok")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - parameters", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "{{ .PARAM }}",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			resultChan, err := nonBlockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).Should(BeNil())
			Expect(result.stdout.Bytes()).Should(Equal([]byte("parameters")))
			Expect(result.stderr.Bytes()).Should(HaveLen(0))
		})

		It("non-blocking - fail", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "false",
						"message": "error",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			resultChan, err := nonBlockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())

			result := <-resultChan
			Expect(result.err).ShouldNot(BeNil())
			Expect(errors.Is(result.err, proto.ErrFailed)).Should(BeTrue())
			Expect(result.stdout.Bytes()).Should(HaveLen(0))
			Expect(result.stderr.Bytes()).Should(ContainSubstring("error"))
		})

		It("blocking - ok", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "ok",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("ok")))
		})

		It("rejects runtime arguments", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
				},
			}
			_, err := nonBlockingCallActionX(ctx, action, nil, []string{"a", "b"}, nil, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrBadRequest)).Should(BeTrue())
		})

		It("blocking - parameters", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "true",
						"message": "{{ .PARAM }}",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			parameters := map[string]string{
				"PARAM": "parameters",
			}
			output, err := blockingCallAction(ctx, action, parameters, nil, nil)
			Expect(err).Should(BeNil())
			Expect(output).Should(Equal([]byte("parameters")))
		})

		It("blocking - fail", func() {
			action := &proto.Action{
				GRPC: &proto.GRPCAction{
					Port:    port,
					Host:    host,
					Service: "test.EchoService",
					Method:  "Echo",
					Request: map[string]string{
						"success": "false",
						"message": "error",
					},
					Response: proto.GRPCResponse{
						Status:  "status",
						Message: "message",
					},
				},
			}
			output, err := blockingCallAction(ctx, action, nil, nil, nil)
			Expect(err).ShouldNot(BeNil())
			Expect(errors.Is(err, proto.ErrFailed)).Should(BeTrue())
			Expect(err.Error()).Should(ContainSubstring("error"))
			Expect(output).Should(BeNil())
		})

		It("sets and gets dynamic grpc message fields", func() {
			fd := dynamicGRPCFieldFile()
			msgDesc := fd.Messages().ByName("Dynamic")
			msg := dynamicpb.NewMessage(msgDesc)

			Expect(setGRPCMessageField(msg, "name", "redis")).Should(Succeed())
			Expect(setGRPCMessageField(msg, "count", "3")).Should(Succeed())
			Expect(setGRPCMessageField(msg, "enabled", "true")).Should(Succeed())
			Expect(setGRPCMessageField(msg, "labels", `{"role":"primary"}`)).Should(Succeed())

			name, err := getGRPCMessageField(msg, "name")
			Expect(err).Should(BeNil())
			Expect(name).Should(Equal("redis"))
			count, err := getGRPCMessageField(msg, "count")
			Expect(err).Should(BeNil())
			Expect(count).Should(Equal("3"))
			enabled, err := getGRPCMessageField(msg, "enabled")
			Expect(err).Should(BeNil())
			Expect(enabled).Should(Equal("true"))

			Expect(setGRPCMessageField(msg, "missing", "value")).Should(MatchError(ContainSubstring("field missing not found")))
			Expect(setGRPCMessageField(msg, "count", "bad")).ShouldNot(Succeed())
			Expect(setGRPCMessageField(msg, "enabled", "bad")).ShouldNot(Succeed())
			Expect(setGRPCMessageField(msg, "labels", "{")).ShouldNot(Succeed())

			_, err = getGRPCMessageField(msg, "missing")
			Expect(err).Should(MatchError(ContainSubstring("field missing not found")))
			_, err = getGRPCMessageField(msg, "labels")
			Expect(err).Should(MatchError(ContainSubstring("unsupported field type")))
		})
	})
})

func dynamicGRPCFieldFile() protoreflect.FileDescriptor {
	str := func(v string) *string { return &v }
	i32 := func(v int32) *int32 { return &v }
	boolp := func(v bool) *bool { return &v }

	labelOptional := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	labelRepeated := descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	typeString := descriptorpb.FieldDescriptorProto_TYPE_STRING
	typeInt32 := descriptorpb.FieldDescriptorProto_TYPE_INT32
	typeBool := descriptorpb.FieldDescriptorProto_TYPE_BOOL
	typeMessage := descriptorpb.FieldDescriptorProto_TYPE_MESSAGE

	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    str("dynamic.proto"),
		Package: str("test"),
		Syntax:  str("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: str("Dynamic"),
			Field: []*descriptorpb.FieldDescriptorProto{
				{Name: str("name"), Number: i32(1), Label: &labelOptional, Type: &typeString, JsonName: str("name")},
				{Name: str("count"), Number: i32(2), Label: &labelOptional, Type: &typeInt32, JsonName: str("count")},
				{Name: str("enabled"), Number: i32(3), Label: &labelOptional, Type: &typeBool, JsonName: str("enabled")},
				{Name: str("labels"), Number: i32(4), Label: &labelRepeated, Type: &typeMessage, TypeName: str(".test.Dynamic.LabelsEntry"), JsonName: str("labels")},
			},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name: str("LabelsEntry"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: str("key"), Number: i32(1), Label: &labelOptional, Type: &typeString, JsonName: str("key")},
					{Name: str("value"), Number: i32(2), Label: &labelOptional, Type: &typeString, JsonName: str("value")},
				},
				Options: &descriptorpb.MessageOptions{MapEntry: boolp(true)},
			}},
		}},
	}, nil)
	Expect(err).Should(BeNil())
	return fd
}
