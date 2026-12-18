package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	defaultStreamIntervalMS = 400
	minStreamIntervalMS     = 150
	maxStreamIntervalMS     = 5000

	defaultDebounceMS = 1200
	maxDebounceMS     = 10000
)

// QQChannelConfig 保存 QQ 官方机器人通道凭据与单聊/群聊参数。
type QQChannelConfig struct {
	Enabled            bool
	AppID              string
	ClientSecret       string
	OwnerOpenID        string
	OwnerMemberOpenIDs []string
	Stream             bool
	Markdown           bool
	StreamIntervalMS   int
	DebounceMS         int
	Sandbox            bool
}

// Channels 汇总 config/channels.json 中已配置的外部消息渠道。
type Channels struct {
	QQ QQChannelConfig
}

type channelsFile struct {
	QQ *qqChannelFile `json:"qq,omitempty"`
}

type qqChannelFile struct {
	Enabled            bool     `json:"enabled"`
	AppID              string   `json:"appId"`
	ClientSecret       string   `json:"clientSecret"`
	OwnerOpenID        string   `json:"ownerOpenId,omitempty"`
	OwnerMemberOpenIDs []string `json:"ownerMemberOpenIds,omitempty"`
	Stream             *bool    `json:"stream,omitempty"`
	Markdown           *bool    `json:"markdown,omitempty"`
	StreamIntervalMS   *int     `json:"streamIntervalMs,omitempty"`
	DebounceMS         *int     `json:"debounceMs,omitempty"`
	Sandbox            bool     `json:"sandbox,omitempty"`
}

// LoadChannels 只读加载并校验 config/channels.json。
func LoadChannels(ctx context.Context, root DataRoot) (Channels, error) {
	if err := ctx.Err(); err != nil {
		return Channels{}, err
	}
	data, err := readConfigFile(root.ChannelsFile)
	if err != nil {
		return Channels{}, err
	}
	var raw channelsFile
	if err := decodeJSONObject(root.ChannelsFile, data, &raw); err != nil {
		return Channels{}, err
	}
	return parseChannels(root.ChannelsFile, &raw)
}

func parseChannels(path string, raw *channelsFile) (Channels, error) {
	qqCfg := QQChannelConfig{
		Stream:           true,
		Markdown:         true,
		StreamIntervalMS: defaultStreamIntervalMS,
		DebounceMS:       defaultDebounceMS,
	}
	if raw == nil || raw.QQ == nil {
		return Channels{QQ: qqCfg}, nil
	}
	q := raw.QQ
	qqCfg.Enabled = q.Enabled
	qqCfg.AppID = strings.TrimSpace(q.AppID)
	qqCfg.ClientSecret = strings.TrimSpace(q.ClientSecret)
	qqCfg.OwnerOpenID = strings.TrimSpace(q.OwnerOpenID)
	qqCfg.Sandbox = q.Sandbox

	if q.Stream != nil {
		qqCfg.Stream = *q.Stream
	}
	if q.Markdown != nil {
		qqCfg.Markdown = *q.Markdown
	}
	if q.StreamIntervalMS != nil {
		if *q.StreamIntervalMS < minStreamIntervalMS || *q.StreamIntervalMS > maxStreamIntervalMS {
			return Channels{}, invalidConfigError(
				path,
				"qq.streamIntervalMs",
				"out_of_range",
				0,
				fmt.Errorf("qq.streamIntervalMs must be between %d and %d", minStreamIntervalMS, maxStreamIntervalMS),
			)
		}
		qqCfg.StreamIntervalMS = *q.StreamIntervalMS
	}
	if q.DebounceMS != nil {
		if *q.DebounceMS < 0 || *q.DebounceMS > maxDebounceMS {
			return Channels{}, invalidConfigError(
				path,
				"qq.debounceMs",
				"out_of_range",
				0,
				fmt.Errorf("qq.debounceMs must be between 0 and %d", maxDebounceMS),
			)
		}
		qqCfg.DebounceMS = *q.DebounceMS
	}
	if strings.ContainsFunc(qqCfg.AppID, unicode.IsControl) {
		return Channels{}, invalidConfigError(path, "qq.appId", "invalid", 0, errors.New("qq.appId contains control characters"))
	}
	if strings.ContainsFunc(qqCfg.ClientSecret, unicode.IsControl) {
		return Channels{}, invalidConfigError(path, "qq.clientSecret", "invalid", 0, errors.New("qq.clientSecret contains control characters"))
	}
	if strings.ContainsFunc(qqCfg.OwnerOpenID, unicode.IsControl) {
		return Channels{}, invalidConfigError(path, "qq.ownerOpenId", "invalid", 0, errors.New("qq.ownerOpenId contains control characters"))
	}
	for _, rawMember := range q.OwnerMemberOpenIDs {
		member := strings.TrimSpace(rawMember)
		if member == "" {
			continue
		}
		if strings.ContainsFunc(member, unicode.IsControl) {
			return Channels{}, invalidConfigError(path, "qq.ownerMemberOpenIds", "invalid", 0, errors.New("qq.ownerMemberOpenIds contains control characters"))
		}
		qqCfg.OwnerMemberOpenIDs = append(qqCfg.OwnerMemberOpenIDs, member)
	}
	if qqCfg.Enabled {
		if qqCfg.AppID == "" {
			return Channels{}, invalidConfigError(path, "qq.appId", "required", 0, errors.New("qq.appId is required when enabled"))
		}
		if qqCfg.ClientSecret == "" {
			return Channels{}, invalidConfigError(path, "qq.clientSecret", "required", 0, errors.New("qq.clientSecret is required when enabled"))
		}
	}
	return Channels{QQ: qqCfg}, nil
}
