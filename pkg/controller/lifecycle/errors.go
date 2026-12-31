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

package lifecycle

import (
	"errors"
	"slices"
	"strings"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

var (
	ErrActionNotDefined     = errors.New("action is not defined")
	ErrActionNotImplemented = errors.New("action is not implemented")
	ErrPreconditionFailed   = errors.New("action precondition is not met")
	ErrActionInProgress     = errors.New("action is in progress")
	ErrActionBusy           = errors.New("action is busy")
	ErrActionResultNotFound = errors.New("action result not found")
	ErrActionTimedOut       = errors.New("action timed-out")
	ErrActionFailed         = errors.New("action failed")
	ErrActionInternalError  = errors.New("action internal error")
)

func IgnoreNotDefined(err error) error {
	if errors.Is(err, ErrActionNotDefined) {
		return nil
	}
	return err
}

type actionError struct {
	error
	code    string
	message string
}

func (e *actionError) Unwrap() error { return e.error }

// ActionErrorDetails preserves a single agent response. For aggregated failures
// it returns the common code (unknown if mixed or missing) and joins agent messages.
func ActionErrorDetails(err error) (code, message string) {
	var aggregate *actionAggregateError
	if errors.As(err, &aggregate) {
		return aggregate.details()
	}
	return singleActionErrorDetails(err)
}

func singleActionErrorDetails(err error) (code, message string) {
	var result *actionError
	if errors.As(err, &result) {
		return result.code, result.message
	}
	return "", ""
}

// ActionMessage returns the agent's message for a single action error.
// The action defines its contents. Callers must decide whether to display it.
func ActionMessage(err error) string {
	_, message := singleActionErrorDetails(err)
	return message
}

// IsActionFailure reports whether err contains at least one real action
// failure. Waiting states are not failures. Aggregate errors are inspected
// child by child so a waiting result from one Pod cannot hide a failure from
// another Pod.
func IsActionFailure(err error) bool {
	if err == nil {
		return false
	}
	var aggregate *actionAggregateError
	if errors.As(err, &aggregate) {
		for _, child := range aggregate.errs {
			if IsActionFailure(child) {
				return true
			}
		}
		return false
	}
	return !errors.Is(err, ErrActionNotDefined) &&
		!errors.Is(err, ErrPreconditionFailed) &&
		!errors.Is(err, ErrActionInProgress) &&
		!errors.Is(err, ErrActionBusy) &&
		!errors.Is(err, ErrActionResultNotFound)
}

type actionAggregateError struct {
	errs []error
}

func newActionAggregateError(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return &actionAggregateError{errs: append([]error(nil), errs...)}
}

func (e *actionAggregateError) Error() string {
	return errors.Join(e.errs...).Error()
}

func (e *actionAggregateError) details() (string, string) {
	var code string
	var messages []string
	for _, err := range e.errs {
		if !IsActionFailure(err) {
			continue
		}
		childCode, message := singleActionErrorDetails(err)
		if childCode == "" || (code != "" && code != childCode) {
			code = proto.Error2Type(proto.ErrUnknown)
		} else {
			code = childCode
		}
		if message != "" {
			messages = append(messages, message)
		}
	}
	// Pod iteration order can change between reconciles. Keep the same
	// diagnostics stable without changing the order of action execution.
	slices.Sort(messages)
	return code, strings.Join(messages, "\n")
}

func (e *actionAggregateError) Is(target error) bool {
	if target == ErrActionNotDefined {
		for _, err := range e.errs {
			if !errors.Is(err, target) {
				return false
			}
		}
		return true
	}
	for _, err := range e.errs {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
