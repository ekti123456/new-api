package service

import (
	"errors"
)

var ErrVerificationContextInvalid = errors.New("The action details are invalid.")

var ErrVerificationForbidden = errors.New("You do not have permission to perform this action.")

var ErrVerificationFailed = errors.New("Verification failed. Please try again.")

var ErrVerificationLocked = errors.New("Two-factor authentication is temporarily locked.")

var ErrVerificationUnavailable = errors.New("This verification method is currently unavailable.")

var ErrVerificationFlowRequired = errors.New("This verification method requires its dedicated verification flow.")
