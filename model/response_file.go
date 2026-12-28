package model

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"gorm.io/gorm/clause"
)

// ResponseFile is a routing receipt, not a copy of the file or its API key.
type ResponseFile struct {
	FileHash    string `gorm:"type:char(64);primaryKey"`
	UserID      int    `gorm:"not null"`
	TokenID     int    `gorm:"not null"`
	ChannelID   int    `gorm:"not null"`
	KeyIndex    int    `gorm:"not null"`
	ProjectHash string `gorm:"type:char(64);not null"`
	ExpiresAt   int64  `gorm:"index;not null"`
}

func FindResponseFiles(ctx context.Context, hashes []string) (map[string]*ResponseFile, error) {
	files := make(map[string]*ResponseFile)
	for batch := range slices.Chunk(hashes, 256) {
		var rows []*ResponseFile
		if err := DB.WithContext(ctx).Where("file_hash IN ?", batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			files[row.FileHash] = row
		}
	}
	return files, nil
}

func (f *ResponseFile) Register(ctx context.Context) (bool, error) {
	db := DB.WithContext(ctx)
	insert := db.Clauses(clause.OnConflict{DoNothing: true}).Create(f)
	if insert.Error != nil || insert.RowsAffected == 0 {
		return false, insert.Error
	}
	db.Where("expires_at > ? AND expires_at <= ?", 0, time.Now().Unix()).Delete(&ResponseFile{})
	return true, nil
}

func (f *ResponseFile) Forget(ctx context.Context) error {
	return DB.WithContext(ctx).Where("user_id = ? AND token_id = ? AND channel_id = ? AND project_hash = ?", f.UserID, f.TokenID, f.ChannelID, f.ProjectHash).Delete(f).Error
}

func IsResponseFilesPath(path string) bool {
	return path == "/v1/files" || path == "/files" || strings.HasPrefix(path, "/v1/files/") || strings.HasPrefix(path, "/files/")
}

func SupportsResponseFiles(channelType int) bool {
	switch channelType {
	case constant.ChannelTypeOpenAI, constant.ChannelTypeNewAPI, constant.ChannelTypeSub2API:
		return true
	}
	return false
}
