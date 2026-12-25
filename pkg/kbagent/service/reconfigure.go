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
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/pkg/errors"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

const (
	reconfigureActionName = "reconfigure"
	udfReconfigurePrefix  = "udf-" + reconfigureActionName
	cmpdReconfigurePrefix = udfReconfigurePrefix + "-cmpd-"
	userReconfigurePrefix = udfReconfigurePrefix + "-user-"

	configFilesCreated = "KB_CONFIG_FILES_CREATED"
	configFilesRemoved = "KB_CONFIG_FILES_REMOVED"
	configFilesUpdated = "KB_CONFIG_FILES_UPDATED"
)

func isReconfigureExec(action *proto.Action) bool {
	return action.Exec != nil && (action.Name == reconfigureActionName ||
		strings.HasPrefix(action.Name, cmpdReconfigurePrefix) ||
		strings.HasPrefix(action.Name, userReconfigurePrefix))
}

func checkReconfigureAction(ctx context.Context, action *proto.Action, req *proto.ActionRequest) error {
	err := checkReconfigure(ctx, req)
	// Filesystem errors can contain private paths.
	var pathErr *os.PathError
	if isReconfigureExec(action) && errors.As(err, &pathErr) {
		return reconfigureExecFailure(err, "")
	}
	return err
}

func executeReconfigure(ctx context.Context, action *proto.Action, parameters map[string]string,
	arguments []string, timeout *int32, retryPolicy *proto.RetryPolicy, capTimeout bool) ([]byte, error) {
	result := retryAction(ctx, action, parameters, arguments, timeout, retryPolicy, capTimeout)
	if result.err == nil {
		return result.stdout.Bytes(), nil
	}
	err := result.err
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	var stderr string
	if result.stderr != nil {
		stderr = result.stderr.String()
	}
	return nil, reconfigureExecFailure(err, stderr)
}

type reconfigureExecError struct {
	cause   error
	message string
}

func (e *reconfigureExecError) Error() string { return e.message }
func (e *reconfigureExecError) Unwrap() error { return e.cause }

// Only a normal exit in the reserved range confirms rejection. In particular,
// an ExitError after a signal has exit code -1, and a start error has no code.
func reconfigureExecFailure(err error, stderr string) error {
	cause := proto.ErrUnknown
	fallback := "Action outcome is unknown"
	var exit *exec.ExitError
	switch {
	case errors.Is(err, proto.ErrTimedOut), errors.Is(err, context.DeadlineExceeded):
		cause = proto.ErrTimedOut
		fallback = "Action timed out"
	case errors.As(err, &exit) && exit.ExitCode() >= 112 && exit.ExitCode() <= 119:
		cause = proto.ErrFailed
		fallback = "Action rejected"
	}

	// Only the action knows which arguments are safe to name in stderr.
	// Even template actions can receive arbitrary runtime arguments.
	message := strings.TrimSpace(stderr)
	if message == "" {
		message = fallback
	}
	const limit = 1024
	message = strings.ToValidUTF8(message, "\uFFFD")
	if len(message) > limit {
		message = strings.ToValidUTF8(message[:limit-3], "") + "..."
	}
	return &reconfigureExecError{cause: cause, message: message}
}

func checkReconfigure(_ context.Context, req *proto.ActionRequest) error {
	if req.Action != reconfigureActionName && !strings.HasPrefix(req.Action, udfReconfigurePrefix) {
		return nil
	}

	if err := checkReconfigureCreated(req); err != nil {
		return err
	}
	if err := checkReconfigureRemoved(req); err != nil {
		return err
	}
	if err := checkReconfigureUpdated(req); err != nil {
		return err
	}
	return nil
}

func checkReconfigureCreated(req *proto.ActionRequest) error {
	created := req.Parameters[configFilesCreated]
	if len(created) > 0 {
		for _, file := range strings.Split(created, ",") {
			exist, err := checkLocalFileExist(file)
			if err != nil {
				return err
			}
			if !exist {
				return errors.Wrapf(proto.ErrPreconditionFailed, "reconfigure - created file is not exist: %s", file)
			}
		}
	}
	return nil
}

func checkReconfigureRemoved(req *proto.ActionRequest) error {
	removed := req.Parameters[configFilesRemoved]
	if len(removed) > 0 {
		for _, file := range strings.Split(removed, ",") {
			exist, err := checkLocalFileExist(file)
			if err != nil {
				return err
			}
			if exist {
				return errors.Wrapf(proto.ErrPreconditionFailed, "reconfigure - removed file is still exist: %s", file)
			}
		}
	}
	return nil
}

func checkReconfigureUpdated(req *proto.ActionRequest) error {
	updated := req.Parameters[configFilesUpdated]
	if len(updated) == 0 {
		return nil
	}

	files := strings.Split(updated, ",")
	for _, item := range files {
		tokens := strings.Split(item, ":")
		if len(tokens) != 2 {
			return errors.Wrapf(proto.ErrBadRequest, "reconfigure - updated files format error: %s", updated)
		}
		file, checksum := tokens[0], tokens[1]
		if err := checkLocalFileUpToDate(file, checksum); err != nil {
			return errors.Wrapf(proto.ErrPreconditionFailed, "reconfigure - %s", err.Error())
		}
	}
	return nil
}

func checkLocalFileExist(file string) (bool, error) {
	// #nosec G304
	_, err := os.Stat(file)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func checkLocalFileUpToDate(file, checksum string) error {
	// #nosec G304
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	actual := fmt.Sprintf("%x", sha256.Sum256(content))
	if actual != checksum {
		return fmt.Errorf("updated file is not up-to-date %s: expected %s, got %s", file, checksum, actual)
	}
	return nil
}
