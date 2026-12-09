package model

import (
	"errors"
)

var ErrCurrentPasswordInvalid = errors.New("Current password is incorrect.")

var ErrAccountPasswordState = errors.New("Password settings have changed. Reload the page and try again.")

var ErrAccountBindingChanged = errors.New("Account bindings have changed. Start this operation again.")

var ErrLastLoginMethod = errors.New("Add another login method before unlinking this account.")
