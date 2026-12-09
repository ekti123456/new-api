package common

import (
	"errors"
)

var ErrAccountPasswordLength = errors.New("Password must contain between 8 and 128 characters.")

var ErrAccountPasswordSame = errors.New("New password must be different from current password")

var ErrPasswordLegacyLimit = errors.New("Long passwords are unavailable until the password storage upgrade is complete.")
