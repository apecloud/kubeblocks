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
	"strings"

	"github.com/pkg/errors"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

const (
	reconfigureActionName = "reconfigure"
	udfReconfigurePrefix  = "udf-" + reconfigureActionName
	cmpdReconfigurePrefix = udfReconfigurePrefix + "-cmpd-"
	userReconfigurePrefix = udfReconfigurePrefix + "-user-"

	reconfigureRejectedExitCodeMin = 112
	reconfigureRejectedExitCodeMax = 119

	configFilesCreated = "KB_CONFIG_FILES_CREATED"
	configFilesRemoved = "KB_CONFIG_FILES_REMOVED"
	configFilesUpdated = "KB_CONFIG_FILES_UPDATED"
)

func init() {
	registerActionErrorHandler(isReconfigureExec, handleReconfigureExecError)
}

func isReconfigureExec(action *proto.Action) bool {
	return action.Exec != nil && (action.Name == reconfigureActionName ||
		strings.HasPrefix(action.Name, cmpdReconfigurePrefix) ||
		strings.HasPrefix(action.Name, userReconfigurePrefix))
}

func handleReconfigureExecError(err error) error {
	var failure *execError
	var pathErr *os.PathError
	switch {
	case errors.As(err, &failure):
		return handleReconfigureExecFailure(err, failure.exitCode, failure.stderr)
	case errors.As(err, &pathErr), errors.Is(err, proto.ErrTimedOut),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// Filesystem errors can contain private paths. A canceled retry
		// interval has no current attempt's stderr.
		return handleReconfigureExecFailure(err, 0, "")
	default:
		return err
	}
}

type reconfigureExecError struct {
	cause   error
	message string
}

func (e *reconfigureExecError) Error() string { return e.message }
func (e *reconfigureExecError) Unwrap() error { return e.cause }

// Only a normal exit in the reserved range confirms rejection. In particular,
// an ExitError after a signal has exit code -1, and a start error has no code.
func handleReconfigureExecFailure(err error, exitCode int, stderr string) error {
	cause := proto.ErrUnknown
	fallback := "Action outcome is unknown"
	switch {
	case errors.Is(err, proto.ErrTimedOut), errors.Is(err, context.DeadlineExceeded):
		cause = proto.ErrTimedOut
		fallback = "Action timed out"
	case exitCode >= reconfigureRejectedExitCodeMin && exitCode <= reconfigureRejectedExitCodeMax:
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
