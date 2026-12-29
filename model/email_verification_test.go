package model

import (
	"errors"
	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

func TestEmailChallengeLatestExpiryAndRollback(t *testing.T) {
	setupUserUpdateTestState(t)
	const email = "local@example.com"
	require.NoError(t, StoreEmailVerification(email, "e422a1"))
	require.NoError(t, StoreEmailVerification(email, "ab2332"))
	require.Error(t, CheckEmailVerification(email, "e422a1"))
	require.Error(t, CancelEmailVerification(email, "e422a1"))
	require.NoError(t, CheckEmailVerification("LOCAL@example.com", "ab2332"))
	require.Error(t, CheckEmailVerification("other@example.com", "ab2332"))
	user := User{Username: "registered", Password: "initial", Email: email, AffCode: "init", Status: common.UserStatusEnabled}
	require.NoError(t, DB.Create(&User{Username: user.Username, AffCode: "another"}).Error)
	require.Error(t, user.InsertWithEmailCode(0, "ab2332"))
	require.NoError(t, CheckEmailVerification(email, "ab2332"))
	user = User{Username: "registered-ok", Password: "initial", Email: email, AffCode: "init", Status: common.UserStatusEnabled}
	require.NoError(t, user.InsertWithEmailCode(0, "ab2332"))
	assert.ErrorIs(t, CheckEmailVerification(email, "ab2332"), ErrAuthFlowConsumed)
	require.NoError(t, StoreEmailVerification(email, "b12345"))
	require.NoError(t, CheckEmailVerification(email, "b12345"))
	require.NoError(t, DB.Model(&AuthFlow{}).Where("purpose = ?", emailVerificationPurpose).Update("expires_at", time.Now().Add(-time.Hour)).Error)
	require.ErrorIs(t, CheckEmailVerification(email, "b12345"), ErrAuthFlowExpired)
}

func TestPasswordResetSingleUseAndExpiry(t *testing.T) {
	setupUserUpdateTestState(t)
	user := User{Username: "shared", Email: "shared@example.com", Password: "old", Status: common.UserStatusEnabled, AffCode: "share", AuthVersion: 1}
	require.NoError(t, DB.Create(&user).Error)
	expired, err := CreatePasswordResetLink(&user)
	require.NoError(t, err)
	require.NoError(t, DB.Model(&AuthFlow{}).Where("user_id = ?", user.Id).Update("expires_at", time.Now().Add(-time.Minute)).Error)
	_, err = ResetPasswordWithLink(user.Email, expired)
	require.ErrorIs(t, err, ErrAuthFlowExpired)
	token, err := CreatePasswordResetLink(&user)
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan error, 4)
	for range 4 {
		wg.Go(func() { _, e := ResetPasswordWithLink(user.Email, token); results <- e })
	}
	wg.Wait()
	close(results)
	successes := 0
	for e := range results {
		if e == nil {
			successes++
			continue
		}
		assert.True(t, errors.Is(e, ErrAuthFlowInvalid) || errors.Is(e, ErrAuthFlowConsumed), "%v", e)
	}
	require.Equal(t, 1, successes)
	var current User
	require.NoError(t, DB.First(&current, user.Id).Error)
	require.Equal(t, user.AuthVersion+1, current.AuthVersion)
}
