package model

import (
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const emailVerificationPurpose = "verify_email"

func verificationSlot(email string) string { return "verify-email:" + NormalizeEmail(email) }

func verificationMatch(email, code string) AuthFlowMatch {
	return AuthFlowMatch{
		Purpose:  emailVerificationPurpose,
		Provider: authFlowTokenHash(verificationSlot(email) + "\x00" + code),
	}
}

// Registration and account binding use the same email challenge. Only the
// newest code per normalized address can be consumed, including across nodes.
func StoreEmailVerification(email, code string) error {
	if NormalizeEmail(email) == "" || code == "" {
		return ErrAuthFlowInvalid
	}
	now := time.Now()
	flow := AuthFlow{
		TokenHash: authFlowTokenHash(verificationSlot(email)),
		Purpose:   emailVerificationPurpose,
		Provider:  verificationMatch(email, code).Provider,
		CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(common.VerificationValidMinutes) * time.Minute),
	}
	return DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "token_hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"provider", "created_at", "expires_at", "consumed_at"}),
	}).Create(&flow).Error
}

func CheckEmailVerification(email, code string) error {
	if NormalizeEmail(email) == "" || code == "" {
		return ErrAuthFlowInvalid
	}
	_, err := GetAuthFlow(verificationSlot(email), verificationMatch(email, code))
	return err
}

func consumeEmailVerification(email, code string, action func(*gorm.DB, *AuthFlow) error) error {
	if NormalizeEmail(email) == "" || code == "" {
		return ErrAuthFlowInvalid
	}
	_, err := ConsumeAuthFlowWithAction(verificationSlot(email), verificationMatch(email, code), action)
	return err
}

func CancelEmailVerification(email, code string) error {
	return consumeEmailVerification(email, code, nil)
}

func (user *User) InsertWithEmailCode(inviterID int, code string) error {
	err := consumeEmailVerification(user.Email, code, func(tx *gorm.DB, _ *AuthFlow) error {
		return user.InsertWithTx(tx, inviterID)
	})
	if err != nil {
		return err
	}
	user.finishInsert(inviterID)
	return nil
}

func BindEmailWithCode(user *User, email, code string) error {
	err := consumeEmailVerification(email, code, func(tx *gorm.DB, _ *AuthFlow) error {
		return bindEmailWithTx(tx, user, NormalizeEmail(email))
	})
	if err != nil {
		return err
	}
	return updateUserCache(*user)
}

func IsInvalidVerification(err error) bool {
	return errors.Is(err, ErrAuthFlowInvalid) || errors.Is(err, ErrAuthFlowExpired) || errors.Is(err, ErrAuthFlowConsumed)
}
