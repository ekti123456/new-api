package model

import (
	"errors"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const AuthFlowPurposePasswordReset = "password_reset"

// Bind the link to the same account, email and credential version on every
// node. Neither the email address nor the link token is stored in plaintext.
func passwordResetBinding(user *User) string {
	return authFlowTokenHash("password-reset-v1:" + strconv.FormatInt(user.AuthVersion, 10) + ":" + NormalizeEmail(user.Email))
}

func CreatePasswordResetLink(user *User) (string, error) {
	if user == nil || user.Id <= 0 || NormalizeEmail(user.Email) == "" {
		return "", ErrAuthFlowInvalid
	}
	token, _, err := CreateAuthFlow(AuthFlowCreate{
		Purpose:   AuthFlowPurposePasswordReset,
		UserId:    user.Id,
		Provider:  passwordResetBinding(user),
		ExpiresAt: time.Now().Add(time.Duration(common.VerificationValidMinutes) * time.Minute),
	})
	return token, err
}

// ResetPasswordWithLink commits link consumption, auth-version bump and
// password change together. The client may submit to a different node.
func ResetPasswordWithLink(email, token string) (string, error) {
	email = NormalizeEmail(email)
	if email == "" || token == "" {
		return "", ErrAuthFlowInvalid
	}
	match := AuthFlowMatch{Purpose: AuthFlowPurposePasswordReset}
	flow, err := GetAuthFlow(token, match)
	if err != nil {
		return "", err
	}
	user, err := GetUniqueUserByEmail(email)
	if errors.Is(err, ErrEmailNotFound) || errors.Is(err, ErrEmailAmbiguous) {
		return "", ErrAuthFlowInvalid
	}
	if err != nil {
		return "", err
	}
	if flow.UserId != user.Id || flow.Provider != passwordResetBinding(user) {
		return "", ErrAuthFlowInvalid
	}
	match.UserId, match.Provider = user.Id, flow.Provider
	password := common.GenerateVerificationCode(12)
	hash, err := common.Password2Hash(password)
	if err != nil {
		return "", err
	}
	_, err = ConsumeAuthFlowWithAction(token, match, func(tx *gorm.DB, claim *AuthFlow) error {
		var current User
		err := lockForUpdate(tx).Select("id", "email", "auth_version").Where("id = ?", user.Id).First(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrAuthFlowInvalid
		}
		if err != nil {
			return err
		}
		if passwordResetBinding(&current) != claim.Provider {
			return ErrAuthFlowInvalid
		}
		// Superseded requests stay invalid even if a newer link was used.
		var newer int64
		if err := tx.Model(&AuthFlow{}).Where("user_id = ? AND purpose = ? AND id > ?", user.Id, claim.Purpose, claim.Id).Count(&newer).Error; err != nil {
			return err
		}
		if newer != 0 {
			return ErrAuthFlowInvalid
		}
		return setResetPasswordWithTx(tx, user.Id, hash)
	})
	if err != nil {
		return "", err
	}
	if err := finishPasswordReset(user.Id); err != nil {
		return "", err
	}
	return password, nil
}
