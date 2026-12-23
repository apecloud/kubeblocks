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

type reconfigureError struct {
	error
	diagnostic string
}

func (e *reconfigureError) Unwrap() error { return e.error }

// ReconfigureDiagnostic returns only a displayable diagnostic for one
// Reconfigure call. Callers should use a safe default when it is empty.
func ReconfigureDiagnostic(err error) string {
	var result *reconfigureError
	if errors.As(err, &result) {
		return result.diagnostic
	}
	return ""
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
