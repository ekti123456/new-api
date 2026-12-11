package model

import (
	"errors"
	"fmt"

	"sort"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// These rows are administrative state, never request-path caches. User row
// locks serialize policy decisions, manual status changes and policy releases.
type CodexPolicyUserState struct {
	UserID            int   `json:"user_id" gorm:"primaryKey;autoIncrement:false"`
	Revision          int64 `json:"revision" gorm:"not null"`
	ResetAfterID      int64 `json:"reset_after_id" gorm:"not null"`
	BannedAuthVersion int64 `json:"-" gorm:"not null"`
}

type CodexPolicyRestrictionEvent struct {
	ID             int64  `json:"id" gorm:"primaryKey"`
	IP             string `json:"ip,omitempty" gorm:"size:64;not null;index"`
	InstallationID string `json:"installation_id,omitempty" gorm:"size:36;index"`
	UserID         int    `json:"user_id" gorm:"not null;index"`
	DecisionID     string `json:"decision_id" gorm:"size:128;not null"`
	Action         string `json:"action" gorm:"size:32;not null"`
	ActorID        int    `json:"actor_id" gorm:"not null"`
	Reason         string `json:"reason" gorm:"size:300;not null"`
	CreatedAt      int64  `json:"created_at" gorm:"not null;index"`
}

type CodexPolicyDeviceBlockView struct {
	CodexPolicyDeviceBlock
	RequestID  string `json:"request_id"`
	ReasonCode string `json:"reason_code"`
}

func ListCodexPolicyDeviceBlocks(installationID string, userID int, status string, offset, limit int, now int64) ([]CodexPolicyDeviceBlockView, int64, error) {
	query := DB.Model(&CodexPolicyDeviceBlock{})
	if installationID != "" {
		parsed := common.NormalizeCodexInstallationID(installationID)
		if parsed == "" {
			return nil, 0, fmt.Errorf("invalid installation ID")
		}
		query = query.Where("codex_policy_device_blocks.installation_id = ?", parsed)
	}
	if userID > 0 {
		query = query.Where("codex_policy_device_blocks.user_id = ?", userID)
	}
	switch status {
	case "active", "":
		query = query.Where("revoked_at = ? AND expires_at > ?", 0, now)
	case "expired":
		query = query.Where("revoked_at = ? AND expires_at <= ?", 0, now)
	case "revoked":
		query = query.Where("revoked_at > ?", 0)
	case "all":
	default:
		return nil, 0, fmt.Errorf("invalid restriction status")
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if offset < 0 {
		offset = 0
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows := []CodexPolicyDeviceBlockView{}
	err := query.Select("codex_policy_device_blocks.*, codex_policy_decisions.request_id, codex_policy_decisions.reason_code").
		Joins("LEFT JOIN codex_policy_decisions ON codex_policy_decisions.decision_id = codex_policy_device_blocks.decision_id").
		Order("codex_policy_device_blocks.created_at DESC").Order("codex_policy_device_blocks.installation_id ASC").Offset(offset).Limit(limit).Scan(&rows).Error
	return rows, total, err
}

type CodexPolicyRestrictionDetails struct {
	UserID            int                           `json:"user_id"`
	Username          string                        `json:"username"`
	UserStatus        int                           `json:"user_status"`
	UserAuthVersion   int64                         `json:"user_auth_version"`
	PolicyDisabled    bool                          `json:"policy_disabled"`
	State             CodexPolicyUserState          `json:"state"`
	ActiveStrikes     int64                         `json:"active_strikes"`
	ActiveDevices     []CodexPolicyDeviceBlockView  `json:"active_devices"`
	ActiveDeviceCount int64                         `json:"active_device_count"`
	Events            []CodexPolicyRestrictionEvent `json:"events"`
}

func GetCodexPolicyRestrictions(userID int, windowSeconds int, now int64) (CodexPolicyRestrictionDetails, error) {
	detail := CodexPolicyRestrictionDetails{UserID: userID, State: CodexPolicyUserState{UserID: userID}, Events: []CodexPolicyRestrictionEvent{}}
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		// A coherent confirmation snapshot; the write compares both versions.
		if err := lockForUpdate(tx).Unscoped().Where("id = ?", userID).First(&user).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		detail.Username, detail.UserStatus, detail.UserAuthVersion = user.Username, user.Status, user.AuthVersion
		if err := tx.Where("user_id = ?", userID).Find(&detail.State).Error; err != nil {
			return err
		}
		detail.PolicyDisabled = !user.DeletedAt.Valid && user.Status == common.UserStatusDisabled && detail.State.BannedAuthVersion == user.AuthVersion
		if err := tx.Model(&CodexPolicyDecision{}).Where("user_id = ? AND strike_counted = ? AND created_at >= ? AND id > ?", userID, true, now-int64(windowSeconds), detail.State.ResetAfterID).Count(&detail.ActiveStrikes).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Order("id DESC").Limit(20).Find(&detail.Events).Error
	})
	if err != nil {
		return detail, err
	}
	detail.ActiveDevices, detail.ActiveDeviceCount, err = ListCodexPolicyDeviceBlocks("", userID, "active", 0, 100, now)
	return detail, err
}

var ErrPolicyRestrictionsChanged = errors.New("restrictions changed; reload before releasing")
var ErrAccountNotPolicyDisabled = errors.New("account was not disabled by this policy; use user management")
var ErrInvalidPolicyRelease = errors.New("invalid restriction release")

type CodexPolicyDeviceRelease struct {
	InstallationID string `json:"installation_id"`
	DecisionID     string `json:"decision_id"`
}

type CodexPolicyRelease struct {
	UserID          int                        `json:"user_id"`
	StateRevision   *int64                     `json:"state_revision"`
	UserAuthVersion int64                      `json:"user_auth_version"`
	Devices         []CodexPolicyDeviceRelease `json:"devices"`
	RestoreAccount  bool                       `json:"restore_account"`
	ResetStrikes    bool                       `json:"reset_strikes"`
	Reason          string                     `json:"reason"`
}

// Release is explicit, bounded and conditional. Replaying an old confirmation
// cannot delete a newer ban or clear strikes accumulated after that snapshot.
func ReleaseCodexPolicyRestrictions(input CodexPolicyRelease, actorID int) error {
	input.Reason = strings.TrimSpace(input.Reason)
	if input.UserID <= 0 || actorID <= 0 || len(input.Devices) > 100 || len(input.Reason) > 300 || input.Reason == "" || (len(input.Devices) == 0 && !input.RestoreAccount && !input.ResetStrikes) {
		return ErrInvalidPolicyRelease
	}
	devices := append([]CodexPolicyDeviceRelease(nil), input.Devices...)
	seen := map[string]bool{}
	for i := range devices {
		installationID := common.NormalizeCodexInstallationID(devices[i].InstallationID)
		if installationID == "" || devices[i].DecisionID == "" || len(devices[i].DecisionID) > 128 {
			return ErrInvalidPolicyRelease
		}
		devices[i].InstallationID = installationID
		if seen[devices[i].InstallationID] {
			return ErrInvalidPolicyRelease
		}
		seen[devices[i].InstallationID] = true
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].InstallationID < devices[j].InstallationID })
	now := time.Now().Unix()
	var nextAuthVersion int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Unscoped().Where("id = ?", input.UserID).First(&user).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) || input.RestoreAccount || input.ResetStrikes {
				return err
			}
			// A deleted user must not make a surviving shared-device ban permanent.
			user.Id = input.UserID
		}
		state := CodexPolicyUserState{UserID: user.Id}
		if err := tx.Where("user_id = ?", user.Id).Find(&state).Error; err != nil {
			return err
		}
		if input.ResetStrikes || input.RestoreAccount {
			if input.StateRevision == nil || *input.StateRevision != state.Revision || input.UserAuthVersion != user.AuthVersion {
				return ErrPolicyRestrictionsChanged
			}
		}
		if input.RestoreAccount {
			if user.DeletedAt.Valid || user.Role >= common.RoleAdminUser || user.Status != common.UserStatusDisabled || state.BannedAuthVersion != user.AuthVersion {
				return ErrAccountNotPolicyDisabled
			}
			var err error
			nextAuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
			if err != nil {
				return err
			}
			if err := tx.Model(&User{}).Where("id = ?", user.Id).Update("status", common.UserStatusEnabled).Error; err != nil {
				return err
			}
			state.BannedAuthVersion = 0
			if err := tx.Create(&CodexPolicyRestrictionEvent{UserID: user.Id, Action: "restore_account", ActorID: actorID, Reason: input.Reason, CreatedAt: now}).Error; err != nil {
				return err
			}
		}
		for _, item := range devices {
			result := tx.Model(&CodexPolicyDeviceBlock{}).Where("installation_id = ? AND user_id = ? AND decision_id = ? AND revoked_at = ? AND expires_at > ?", item.InstallationID, user.Id, item.DecisionID, 0, now).
				Updates(map[string]interface{}{"revoked_at": now, "revoked_by": actorID, "revoke_reason": input.Reason})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrPolicyRestrictionsChanged
			}
			if err := tx.Create(&CodexPolicyRestrictionEvent{UserID: user.Id, InstallationID: item.InstallationID, DecisionID: item.DecisionID, Action: "release_device", ActorID: actorID, Reason: input.Reason, CreatedAt: now}).Error; err != nil {
				return err
			}
		}
		if input.ResetStrikes {
			var last CodexPolicyDecision
			if err := tx.Where("user_id = ?", user.Id).Order("id DESC").Limit(1).Find(&last).Error; err != nil {
				return err
			}
			state.ResetAfterID = last.ID
			if err := tx.Create(&CodexPolicyRestrictionEvent{UserID: user.Id, Action: "reset_strikes", ActorID: actorID, Reason: input.Reason, CreatedAt: now}).Error; err != nil {
				return err
			}
		}
		state.Revision++
		return tx.Save(&state).Error
	})
	if err != nil {
		return err
	}
	if nextAuthVersion > 0 {
		if err := publishCommittedUserAuthVersion(input.UserID, nextAuthVersion); err != nil {
			return err
		}
		if err := PublishUserAuthCache(input.UserID); err != nil {
			return err
		}
		if err := InvalidateUserTokensCache(input.UserID); err != nil {
			return err
		}
	}
	return nil
}

// Used for an administrator's explicit disable, including an already disabled
// user. An automatic-policy release must never undo that separate decision.
func (user *User) DisableByAdministrator() error {
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where("id = ?", user.Id).First(user).Error; err != nil {
			return err
		}
		if user.Role == common.RoleRootUser {
			return errors.New("cannot disable the root user")
		}
		user.Status = common.UserStatusDisabled
		if err := user.UpdateWithTx(tx, false); err != nil {
			return err
		}
		return tx.Model(&CodexPolicyUserState{}).Where("user_id = ?", user.Id).Updates(map[string]interface{}{"banned_auth_version": 0, "revision": gorm.Expr("revision + ?", 1)}).Error
	}); err != nil {
		return err
	}
	if err := PublishUserAuthCache(user.Id); err != nil {
		return err
	}
	_, err := RevokeAllUserSessions(user.Id, "admin_disable")
	return err
}
