package model

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/types"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Channel struct {
	Id                 int     `json:"id"`
	Type               int     `json:"type" gorm:"default:0"`
	Key                string  `json:"key" gorm:"not null"`
	OpenAIOrganization *string `json:"openai_organization"`
	TestModel          *string `json:"test_model"`
	Status             int     `json:"status" gorm:"default:1"`
	Name               string  `json:"name" gorm:"index"`
	Weight             *uint   `json:"weight" gorm:"default:0"`
	CreatedTime        int64   `json:"created_time" gorm:"bigint"`
	TestTime           int64   `json:"test_time" gorm:"bigint"`
	ResponseTime       int     `json:"response_time"` // in milliseconds
	BaseURL            *string `json:"base_url" gorm:"column:base_url;default:''"`
	Other              string  `json:"other"`
	Balance            float64 `json:"balance"` // in USD
	BalanceUpdatedTime int64   `json:"balance_updated_time" gorm:"bigint"`
	Models             string  `json:"models"`
	Group              string  `json:"group" gorm:"type:varchar(64);default:'default'"`
	UsedQuota          int64   `json:"used_quota" gorm:"bigint;default:0"`
	ModelMapping       *string `json:"model_mapping" gorm:"type:text"`
	//MaxInputTokens     *int    `json:"max_input_tokens" gorm:"default:0"`
	StatusCodeMapping *string `json:"status_code_mapping" gorm:"type:varchar(1024);default:''"`
	Priority          *int64  `json:"priority" gorm:"bigint;default:0"`
	AutoBan           *int    `json:"auto_ban" gorm:"default:1"`
	OtherInfo         string  `json:"other_info"`
	Tag               *string `json:"tag" gorm:"index"`
	Setting           *string `json:"setting" gorm:"type:text"` // 渠道额外设置
	ParamOverride     *string `json:"param_override" gorm:"type:text"`
	HeaderOverride    *string `json:"header_override" gorm:"type:text"`
	Remark            *string `json:"remark" gorm:"type:varchar(255)" validate:"max=255"`
	// add after v0.8.5
	ChannelInfo ChannelInfo `json:"channel_info" gorm:"type:json"`

	OtherSettings string `json:"settings" gorm:"column:settings"` // 其他设置，存储azure版本等不需要检索的信息，详见dto.ChannelOtherSettings

	// cache info
	Keys                 []string                      `json:"-" gorm:"-"`
	TemporaryAutoDisable *dto.TemporaryAutoDisableInfo `json:"temporary_auto_disable,omitempty" gorm:"-"`
}

const ChannelStatusReasonAllKeysDisabled = "All keys are disabled"

type ChannelInfo struct {
	IsMultiKey             bool                  `json:"is_multi_key"`   // 是否多Key模式
	MultiKeySize           int                   `json:"multi_key_size"` // 多Key模式下的Key数量
	KeyConcurrencyLimit    int                   `json:"key_concurrency_limit,omitempty"`
	MultiKeyStatusList     map[int]int           `json:"multi_key_status_list"`               // key状态列表，key index -> status
	MultiKeyDisabledReason map[int]string        `json:"multi_key_disabled_reason,omitempty"` // key禁用原因列表，key index -> reason
	MultiKeyDisabledTime   map[int]int64         `json:"multi_key_disabled_time,omitempty"`   // key禁用时间列表，key index -> time
	MultiKeyPollingIndex   int                   `json:"multi_key_polling_index"`             // 多Key模式下轮询的key索引
	MultiKeyMode           constant.MultiKeyMode `json:"multi_key_mode"`
}

// Snapshot keeps request metadata independent from concurrent cache status updates.
func (channel *Channel) Snapshot() *Channel {
	lock := GetChannelPollingLock(channel.Id)
	lock.Lock()
	defer lock.Unlock()
	copy := *channel
	copy.Keys = append([]string(nil), channel.GetKeys()...)
	copy.ChannelInfo.MultiKeyStatusList = maps.Clone(channel.ChannelInfo.MultiKeyStatusList)
	copy.ChannelInfo.MultiKeyDisabledReason = maps.Clone(channel.ChannelInfo.MultiKeyDisabledReason)
	copy.ChannelInfo.MultiKeyDisabledTime = maps.Clone(channel.ChannelInfo.MultiKeyDisabledTime)
	return &copy
}

type ChannelSortOptions struct {
	SortBy    string
	SortOrder string
	IDSort    bool
}

var channelSortColumns = map[string]string{
	"id":            "id",
	"name":          "name",
	"priority":      "priority",
	"balance":       "balance",
	"response_time": "response_time",
	"test_time":     "test_time",
}

func NewChannelSortOptions(sortBy string, sortOrder string, idSort bool) ChannelSortOptions {
	normalizedSortBy := strings.ToLower(strings.TrimSpace(sortBy))
	normalizedSortOrder := strings.ToLower(strings.TrimSpace(sortOrder))
	if _, ok := channelSortColumns[normalizedSortBy]; !ok {
		normalizedSortBy = ""
		normalizedSortOrder = ""
	} else if normalizedSortOrder != "asc" {
		normalizedSortOrder = "desc"
	}

	return ChannelSortOptions{
		SortBy:    normalizedSortBy,
		SortOrder: normalizedSortOrder,
		IDSort:    idSort,
	}
}

func (options ChannelSortOptions) Apply(query *gorm.DB) *gorm.DB {
	if columnName, ok := channelSortColumns[options.SortBy]; ok {
		return query.Order(clause.OrderByColumn{
			Column: clause.Column{Name: columnName},
			Desc:   options.SortOrder != "asc",
		})
	}
	if options.IDSort {
		return query.Order(clause.OrderByColumn{
			Column: clause.Column{Name: "id"},
			Desc:   true,
		})
	}
	return query.Order(clause.OrderByColumn{
		Column: clause.Column{Name: "priority"},
		Desc:   true,
	})
}

func resolveChannelSortOptions(idSort bool, sortOptions []ChannelSortOptions) ChannelSortOptions {
	if len(sortOptions) == 0 {
		return NewChannelSortOptions("", "", idSort)
	}
	options := sortOptions[0]
	options.IDSort = options.IDSort || idSort
	return options
}

func NormalizeChannelGroupFilter(group string) string {
	group = strings.TrimSpace(group)
	if group == "" || strings.EqualFold(group, "all") || strings.EqualFold(group, "null") {
		return ""
	}
	return group
}

func channelGroupFilterCondition() string {
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return `CONCAT(',', ` + commonGroupCol + `, ',') LIKE ? ESCAPE '!'`
	}
	return `(',' || ` + commonGroupCol + ` || ',') LIKE ? ESCAPE '!'`
}

func channelGroupFilterPattern(group string) string {
	group = strings.NewReplacer(
		"!", "!!",
		"%", "!%",
		"_", "!_",
	).Replace(group)
	return "%," + group + ",%"
}

func ApplyChannelGroupFilter(query *gorm.DB, group string) *gorm.DB {
	group = NormalizeChannelGroupFilter(group)
	if group == "" {
		return query
	}
	return query.Where(channelGroupFilterCondition(), channelGroupFilterPattern(group))
}

// Value implements driver.Valuer interface
// 必须返回 string 而非 []byte:PG simple protocol 下 []byte 参数按 bytea
// 编码,写 json 列会触发 SQLSTATE 22P02。
func (c ChannelInfo) Value() (driver.Value, error) {
	b, err := common.Marshal(&c)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// Scan implements sql.Scanner interface
func (c *ChannelInfo) Scan(value any) error {
	return common.Unmarshal(jsonScanBytes(value), c)
}

func (channel *Channel) GetKeys() []string {
	if channel.Key == "" {
		return []string{}
	}
	if len(channel.Keys) > 0 {
		return channel.Keys
	}
	trimmed := strings.TrimSpace(channel.Key)
	// If the key starts with '[', try to parse it as a JSON array (e.g., for Vertex AI scenarios)
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := common.Unmarshal([]byte(trimmed), &arr); err == nil {
			res := make([]string, len(arr))
			for i, v := range arr {
				res[i] = string(v)
			}
			return res
		}
	}
	// Otherwise, fall back to splitting by newline
	keys := strings.Split(strings.Trim(channel.Key, "\n"), "\n")
	return keys
}

// KeyPoolVersion binds index-based management operations to an ordered pool without exposing keys.
func (channel *Channel) KeyPoolVersion() string {
	return common.GenerateHMAC(fmt.Sprintf("channel-key-pool:%d:%s", channel.Id, channel.Key))
}

func (channel *Channel) GetNextEnabledKey() (string, int, *types.NewAPIError) {
	return channel.GetNextEnabledKeyExcluding(nil)
}

// GetNextEnabledKeyExcluding selects one enabled key while skipping request-scoped indexes.
func (channel *Channel) GetNextEnabledKeyExcluding(excludedIndexes map[int]struct{}) (string, int, *types.NewAPIError) {
	// If not in multi-key mode, return the original key string directly.
	if !channel.ChannelInfo.IsMultiKey {
		return channel.Key, 0, nil
	}

	// Obtain all keys (split by \n)
	keys := channel.GetKeys()
	if len(keys) == 0 {
		// No keys available, return error, should disable the channel
		return "", 0, types.NewError(errors.New("no keys available"), types.ErrorCodeChannelNoAvailableKey)
	}

	lock := GetChannelPollingLock(channel.Id)
	lock.Lock()
	defer lock.Unlock()

	if channel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling && !common.MemoryCacheEnabled {
		var selected string
		var index int
		var selectionErr *types.NewAPIError
		err := withLockedChannel(channel.Id, func(tx *gorm.DB, latest *Channel) error {
			// The caller's exclusions belong to its original key list.
			if !latest.ChannelInfo.IsMultiKey || latest.Key != channel.Key || latest.ChannelInfo.MultiKeyMode != constant.MultiKeyModePolling {
				return errors.New("channel key pool changed during selection")
			}
			selected, index, selectionErr = latest.selectEnabledKey(excludedIndexes, latest.ChannelInfo.MultiKeyPollingIndex)
			if selectionErr != nil {
				return nil
			}
			return tx.Model(latest).Update("channel_info", latest.ChannelInfo).Error
		})
		if err != nil {
			return "", 0, types.NewError(err, types.ErrorCodeGetChannelFailed)
		}
		return selected, index, selectionErr
	}

	if channel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
		// The polling lock protects this cursor. The cache read lock pins the
		// cached channel until we finish, so a rebuild sees the current cursor.
		channelSyncLock.RLock()
		defer channelSyncLock.RUnlock()
		latest := channelsIDM[channel.Id]
		if latest == nil {
			return "", 0, types.NewError(fmt.Errorf("channel #%d no longer exists", channel.Id), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
		}
		return channel.selectEnabledKey(excludedIndexes, latest.ChannelInfo.MultiKeyPollingIndex)
	}
	return channel.selectEnabledKey(excludedIndexes, 0)
}

func (channel *Channel) selectEnabledKey(excludedIndexes map[int]struct{}, start int) (string, int, *types.NewAPIError) {
	keys := channel.GetKeys()
	statusList := channel.ChannelInfo.MultiKeyStatusList
	// helper to get key status, default to enabled when missing
	getStatus := func(idx int) int {
		if statusList == nil {
			return common.ChannelStatusEnabled
		}
		if status, ok := statusList[idx]; ok {
			return status
		}
		return common.ChannelStatusEnabled
	}

	// Collect indexes of enabled keys
	enabledIdx := make([]int, 0, len(keys))
	for i := range keys {
		if _, excluded := excludedIndexes[i]; excluded {
			continue
		}
		if getStatus(i) == common.ChannelStatusEnabled {
			enabledIdx = append(enabledIdx, i)
		}
	}
	// If no specific status list or none enabled, return an explicit error so caller can
	// properly handle a channel with no available keys (e.g. mark channel disabled).
	// Returning the first key here caused requests to keep using an already-disabled key.
	if len(enabledIdx) == 0 {
		return "", 0, types.NewError(errors.New("no enabled keys"), types.ErrorCodeChannelNoAvailableKey)
	}

	switch channel.ChannelInfo.MultiKeyMode {
	case constant.MultiKeyModeRandom:
		// Randomly pick one enabled key
		selectedIdx := enabledIdx[rand.Intn(len(enabledIdx))]
		return keys[selectedIdx], selectedIdx, nil
	case constant.MultiKeyModePolling:
		if start < 0 || start >= len(keys) {
			start = 0
		}
		for i := range keys {
			idx := (start + i) % len(keys)
			if _, excluded := excludedIndexes[idx]; excluded {
				continue
			}
			if getStatus(idx) == common.ChannelStatusEnabled {
				// update polling index for next call (point to the next position)
				channel.ChannelInfo.MultiKeyPollingIndex = (idx + 1) % len(keys)
				return keys[idx], idx, nil
			}
		}
		// Fallback – should not happen, but return first enabled key
		return keys[enabledIdx[0]], enabledIdx[0], nil
	default:
		// Unknown mode, default to first enabled key (or original key string)
		return keys[enabledIdx[0]], enabledIdx[0], nil
	}
}

func (channel *Channel) GetModels() []string {
	if channel.Models == "" {
		return []string{}
	}
	return strings.Split(strings.Trim(channel.Models, ","), ",")
}

func (channel *Channel) GetGroups() []string {
	if channel.Group == "" {
		return []string{}
	}
	groups := strings.Split(strings.Trim(channel.Group, ","), ",")
	for i, group := range groups {
		groups[i] = strings.TrimSpace(group)
	}
	return groups
}

func (channel *Channel) GetOtherInfo() map[string]any {
	otherInfo := make(map[string]any)
	if channel.OtherInfo != "" {
		err := common.Unmarshal([]byte(channel.OtherInfo), &otherInfo)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		}
	}
	return otherInfo
}

func (channel *Channel) SetOtherInfo(otherInfo map[string]any) {
	otherInfoBytes, err := json.Marshal(otherInfo)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		return
	}
	channel.OtherInfo = string(otherInfoBytes)
}

// RecalculateMultiKeyStatus derives the channel status from its key states.
func (channel *Channel) RecalculateMultiKeyStatus() bool {
	if !channel.ChannelInfo.IsMultiKey {
		return false
	}

	keys := channel.GetKeys()
	if len(keys) == 0 {
		return false
	}

	hasEnabledKey := false
	hasAutoDisabledKey := false
	for keyIndex := range keys {
		keyStatus, exists := channel.ChannelInfo.MultiKeyStatusList[keyIndex]
		if !exists || keyStatus == common.ChannelStatusEnabled {
			hasEnabledKey = true
			break
		}
		if keyStatus == common.ChannelStatusAutoDisabled {
			hasAutoDisabledKey = true
		}
	}

	status := common.ChannelStatusManuallyDisabled
	if hasEnabledKey {
		status = common.ChannelStatusEnabled
	} else if hasAutoDisabledKey {
		status = common.ChannelStatusAutoDisabled
	}

	statusChanged := channel.Status != status
	channel.Status = status
	if status == common.ChannelStatusEnabled {
		// An enabled channel must not retain an aggregate disabled reason.
		info := channel.GetOtherInfo()
		_, hasReason := info["status_reason"]
		_, hasTime := info["status_time"]
		if hasReason || hasTime {
			delete(info, "status_reason")
			delete(info, "status_time")
			channel.SetOtherInfo(info)
		}
	} else if statusChanged {
		info := channel.GetOtherInfo()
		if status == common.ChannelStatusAutoDisabled {
			info["status_reason"] = "All keys are disabled"
		} else {
			info["status_reason"] = "All keys are manually disabled"
		}
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
	}
	return statusChanged
}

// HasManualChannelOverride distinguishes an explicit channel disable from key exhaustion.
func (channel *Channel) HasManualChannelOverride() bool {
	if channel.Status != common.ChannelStatusManuallyDisabled {
		return false
	}
	reason, _ := channel.GetOtherInfo()["status_reason"].(string)
	return reason != ChannelStatusReasonAllKeysDisabled && reason != "All keys are manually disabled"
}

func (channel *Channel) GetTag() string {
	if channel.Tag == nil {
		return ""
	}
	return *channel.Tag
}

func (channel *Channel) SetTag(tag string) {
	channel.Tag = &tag
}

func (channel *Channel) GetAutoBan() bool {
	if channel.AutoBan == nil {
		return true
	}
	return *channel.AutoBan == 1
}

func (channel *Channel) Save() error {
	return DB.Save(channel).Error
}

// saveStatusState persists only the fields owned by the channel status flow.
// Keeping this allowlist here prevents a stale channel snapshot from
// overwriting credentials, accounting counters, or channel configuration.
func (channel *Channel) saveStatusState() error {
	if channel.Id == 0 {
		return errors.New("channel ID is 0")
	}
	updates := map[string]any{
		"status":     channel.Status,
		"other_info": channel.OtherInfo,
	}
	if channel.ChannelInfo.IsMultiKey {
		updates["channel_info"] = channel.ChannelInfo
	}
	return DB.Model(&Channel{}).Where("id = ?", channel.Id).Updates(updates).Error
}

func GetAllChannels(startIdx int, num int, selectAll bool, idSort bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	var err error
	order := resolveChannelSortOptions(idSort, sortOptions)
	if selectAll {
		err = order.Apply(DB).Find(&channels).Error
	} else {
		err = order.Apply(DB).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	}
	return channels, err
}

func GetChannelsByTag(tag string, idSort bool, selectAll bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	order := resolveChannelSortOptions(idSort, sortOptions)
	query := order.Apply(DB.Where("tag = ?", tag))
	if !selectAll {
		query = query.Omit("key")
	}
	err := query.Find(&channels).Error
	return channels, err
}

func SearchChannels(keyword string, group string, model string, idSort bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	modelsCol := "`models`"

	// 如果是 PostgreSQL，使用双引号
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		modelsCol = `"models"`
	}

	baseURLCol := "`base_url`"
	// 如果是 PostgreSQL，使用双引号
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		baseURLCol = `"base_url"`
	}

	order := resolveChannelSortOptions(idSort, sortOptions)

	// 构造基础查询
	baseQuery := DB.Model(&Channel{}).Omit("key")

	// 构造WHERE子句
	whereClause := "(id = ? OR name LIKE ? OR " + commonKeyCol + " = ? OR " + baseURLCol + " LIKE ?) AND " + modelsCol + " LIKE ?"
	args := []any{common.String2Int(keyword), "%" + keyword + "%", keyword, "%" + keyword + "%", "%" + model + "%"}
	baseQuery = ApplyChannelGroupFilter(baseQuery.Where(whereClause, args...), group)

	// 执行查询
	err := order.Apply(baseQuery).Find(&channels).Error
	if err != nil {
		return nil, err
	}
	return channels, nil
}

// GetChannelById loads a channel directly from the database, bypassing the
// in-memory channel cache.
//
// WARNING: do NOT call this on request hot paths (middleware, distribution,
// relay submit/retry, polling). Every call is a synchronous DB query and will
// not see cache-only state. Use CacheGetChannel instead: it serves from the
// in-memory cache and falls back to this function automatically when
// MemoryCacheEnabled is false. Direct use is appropriate only where fresh DB
// state is required, e.g. admin CRUD, channel testing, or cache (re)building.
func GetChannelById(id int, selectAll bool) (*Channel, error) {
	channel := &Channel{Id: id}
	var err error = nil
	if selectAll {
		err = DB.First(channel, "id = ?", id).Error
	} else {
		err = DB.Omit("key").First(channel, "id = ?", id).Error
	}
	if err != nil {
		return nil, err
	}
	return channel, nil
}

func BatchInsertChannels(channels []Channel) error {
	if len(channels) == 0 {
		return nil
	}
	tx := DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	for _, chunk := range lo.Chunk(channels, 50) {
		if err := tx.Create(&chunk).Error; err != nil {
			tx.Rollback()
			return err
		}
		for _, channel_ := range chunk {
			if err := channel_.AddAbilities(tx); err != nil {
				tx.Rollback()
				return err
			}
		}
	}
	return tx.Commit().Error
}

func BatchDeleteChannels(ids []int) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// 使用事务 分批删除channel表和abilities表
	tx := DB.Begin()
	if tx.Error != nil {
		return 0, tx.Error
	}
	var deletedCount int64
	for _, chunk := range lo.Chunk(ids, 200) {
		result := tx.Where("id in (?)", chunk).Delete(&Channel{})
		if result.Error != nil {
			tx.Rollback()
			return 0, result.Error
		}
		deletedCount += result.RowsAffected
		if err := tx.Where("channel_id in (?)", chunk).Delete(&Ability{}).Error; err != nil {
			tx.Rollback()
			return 0, err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return 0, err
	}
	return deletedCount, nil
}

func (channel *Channel) GetPriority() int64 {
	if channel.Priority == nil {
		return 0
	}
	return *channel.Priority
}

func (channel *Channel) GetWeight() int {
	if channel.Weight == nil {
		return 0
	}
	return int(*channel.Weight)
}

func (channel *Channel) GetBaseURL() string {
	if channel.BaseURL == nil {
		return ""
	}
	url := *channel.BaseURL
	if url == "" {
		url = constant.GetChannelBaseURL(channel.Type)
	}
	return url
}

func (channel *Channel) GetModelMapping() string {
	if channel.ModelMapping == nil {
		return ""
	}
	return *channel.ModelMapping
}

func (channel *Channel) GetStatusCodeMapping() string {
	if channel.StatusCodeMapping == nil {
		return ""
	}
	return *channel.StatusCodeMapping
}

func (channel *Channel) Insert() error {
	var err error
	err = DB.Create(channel).Error
	if err != nil {
		return err
	}
	err = channel.AddAbilities(nil)
	return err
}

// Update persists editable channel fields without allowing a stale snapshot to overwrite health state.
func (channel *Channel) Update(clearModels ...bool) error {
	return channel.update(nil, false, clearModels...)
}

// UpdateWithKeyEdit applies changes to the key list or mode using the locked channel.
func (channel *Channel) UpdateWithKeyEdit(edit func(latest *Channel) error, resetHealth, clearModels bool) error {
	return channel.update(edit, resetHealth, clearModels)
}

func withLockedChannel(id int, update func(*gorm.DB, *Channel) error) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var latest Channel
		if err := lockForUpdate(tx).First(&latest, id).Error; err != nil {
			return err
		}
		return update(tx, &latest)
	})
}

func (channel *Channel) update(edit func(*Channel) error, resetHealth bool, clearModels ...bool) error {
	return withLockedChannel(channel.Id, func(tx *gorm.DB, latest *Channel) error {
		channel.ChannelInfo = latest.ChannelInfo
		if edit != nil {
			if err := edit(latest); err != nil {
				return err
			}
		}
		channel.Status = latest.Status
		latestOtherInfo := latest.GetOtherInfo()
		otherInfo := channel.GetOtherInfo()
		for _, key := range []string{"status_reason", "status_time"} {
			if value, exists := latestOtherInfo[key]; exists {
				otherInfo[key] = value
			} else {
				delete(otherInfo, key)
			}
		}
		channel.SetOtherInfo(otherInfo)

		channel.Keys = nil
		sameKeySet := channel.Key == "" || channel.Key == latest.Key
		if channel.ChannelInfo.IsMultiKey {
			channel.ChannelInfo.MultiKeySize = len(latest.GetKeys())
			if channel.Key != "" {
				channel.ChannelInfo.MultiKeySize = len(channel.GetKeys())
			}
		}
		if resetHealth {
			channel.ChannelInfo.MultiKeyStatusList = nil
			channel.ChannelInfo.MultiKeyDisabledReason = nil
			channel.ChannelInfo.MultiKeyDisabledTime = nil
			channel.ChannelInfo.MultiKeyPollingIndex = 0
		} else if channel.ChannelInfo.IsMultiKey && !sameKeySet {
			// Match retained keys by value so concurrent health changes survive a key-pool edit.
			latestIndexes := make(map[string]int)
			for index, key := range latest.GetKeys() {
				latestIndexes[key] = index
			}
			channel.Keys = nil
			channel.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			channel.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			channel.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			for index, key := range channel.GetKeys() {
				oldIndex, exists := latestIndexes[key]
				if !exists {
					continue
				}
				if status, exists := latest.ChannelInfo.MultiKeyStatusList[oldIndex]; exists {
					channel.ChannelInfo.MultiKeyStatusList[index] = status
				}
				if reason, exists := latest.ChannelInfo.MultiKeyDisabledReason[oldIndex]; exists {
					channel.ChannelInfo.MultiKeyDisabledReason[index] = reason
				}
				if disabledAt, exists := latest.ChannelInfo.MultiKeyDisabledTime[oldIndex]; exists {
					channel.ChannelInfo.MultiKeyDisabledTime[index] = disabledAt
				}
			}
		}
		if channel.ChannelInfo.IsMultiKey && (resetHealth || !sameKeySet) && !latest.HasManualChannelOverride() {
			channel.RecalculateMultiKeyStatus()
		}
		clearKeyConcurrencyLimit := latest.ChannelInfo.KeyConcurrencyLimit != 0 && channel.ChannelInfo.KeyConcurrencyLimit == 0
		updates := tx.Model(channel)
		if clearKeyConcurrencyLimit {
			updates = updates.Omit("channel_info")
		}
		if err := updates.Updates(channel).Error; err != nil {
			return err
		}
		if clearKeyConcurrencyLimit {
			if err := tx.Model(channel).Update("channel_info", channel.ChannelInfo).Error; err != nil {
				return err
			}
		}
		// Struct updates skip zero values; an explicit empty model list must still be saved.
		if len(clearModels) > 0 && clearModels[0] && channel.Models == "" {
			if err := tx.Model(channel).Update("models", "").Error; err != nil {
				return err
			}
		}
		if err := tx.First(channel, channel.Id).Error; err != nil {
			return err
		}
		return channel.UpdateAbilities(tx)
	})
}

// UpdateMultiKeyPool limits management writes to the locked key pool and its routing status.
func UpdateMultiKeyPool(id int, update func(*Channel) error) error {
	return withLockedChannel(id, func(tx *gorm.DB, channel *Channel) error {
		oldKey, oldStatus := channel.Key, channel.Status
		if err := update(channel); err != nil {
			return err
		}
		fields := []string{"channel_info", "status", "other_info"}
		if oldKey != channel.Key {
			fields = append(fields, "key")
		}
		if err := tx.Model(channel).Select(fields).Updates(channel).Error; err != nil {
			return err
		}
		return updateChannelAbilityStatus(tx, channel, oldStatus)
	})
}

func updateChannelAbilityStatus(tx *gorm.DB, channel *Channel, oldStatus int) error {
	if oldStatus == channel.Status {
		return nil
	}
	return tx.Model(&Ability{}).Where("channel_id = ?", channel.Id).Update("enabled", channel.Status == common.ChannelStatusEnabled).Error
}

func (channel *Channel) UpdateResponseTime(responseTime int64) {
	err := DB.Model(channel).Select("response_time", "test_time").Updates(Channel{
		TestTime:     common.GetTimestamp(),
		ResponseTime: int(responseTime),
	}).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update response time: channel_id=%d, error=%v", channel.Id, err))
	}
}

func (channel *Channel) UpdateBalance(balance float64) {
	err := DB.Model(channel).Select("balance_updated_time", "balance").Updates(Channel{
		BalanceUpdatedTime: common.GetTimestamp(),
		Balance:            balance,
	}).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update balance: channel_id=%d, error=%v", channel.Id, err))
	}
}

func (channel *Channel) Delete() error {
	var err error
	err = DB.Delete(channel).Error
	if err != nil {
		return err
	}
	err = channel.DeleteAbilities()
	return err
}

var channelStatusLock sync.Mutex

// channelPollingLocks stores locks for each channel.id to ensure thread-safe polling
var channelPollingLocks sync.Map

// GetChannelPollingLock returns or creates a mutex for the given channel ID
func GetChannelPollingLock(channelId int) *sync.Mutex {
	if lock, exists := channelPollingLocks.Load(channelId); exists {
		return lock.(*sync.Mutex)
	}
	// Create new lock for this channel
	newLock := &sync.Mutex{}
	actual, _ := channelPollingLocks.LoadOrStore(channelId, newLock)
	return actual.(*sync.Mutex)
}

// CleanupChannelPollingLocks removes locks for channels that no longer exist
// This is optional and can be called periodically to prevent memory leaks
func CleanupChannelPollingLocks() {
	var activeChannelIds []int
	DB.Model(&Channel{}).Pluck("id", &activeChannelIds)

	activeChannelSet := make(map[int]bool)
	for _, id := range activeChannelIds {
		activeChannelSet[id] = true
	}

	channelPollingLocks.Range(func(key, value any) bool {
		channelId := key.(int)
		if !activeChannelSet[channelId] {
			channelPollingLocks.Delete(channelId)
		}
		return true
	})
}

// handlerMultiKeyUpdate updates one key and keeps the aggregate channel status consistent.
func handlerMultiKeyUpdate(channel *Channel, usingKey string, status int, reason string) bool {
	keys := channel.GetKeys()
	if len(keys) == 0 {
		if channel.Status == status {
			return false
		}
		channel.Status = status
		return true
	}

	keyIndex := -1
	for i, key := range keys {
		if key == usingKey {
			keyIndex = i
			break
		}
	}
	if keyIndex < 0 {
		if usingKey != "" {
			common.SysLog(fmt.Sprintf("failed to update multi-key status: channel_id=%d, using key not found", channel.Id))
			return false
		}
		if channel.Status == status && reason == "" {
			return false
		}
		channel.Status = status
		info := channel.GetOtherInfo()
		info["status_reason"] = reason
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
		return true
	}

	if channel.ChannelInfo.MultiKeyStatusList == nil {
		channel.ChannelInfo.MultiKeyStatusList = make(map[int]int)
	}
	currentStatus, exists := channel.ChannelInfo.MultiKeyStatusList[keyIndex]
	if !exists {
		currentStatus = common.ChannelStatusEnabled
	}
	if currentStatus == common.ChannelStatusManuallyDisabled && status == common.ChannelStatusAutoDisabled {
		return false
	}
	if currentStatus == status {
		return false
	}

	if status == common.ChannelStatusEnabled {
		delete(channel.ChannelInfo.MultiKeyStatusList, keyIndex)
		delete(channel.ChannelInfo.MultiKeyDisabledReason, keyIndex)
		delete(channel.ChannelInfo.MultiKeyDisabledTime, keyIndex)
	} else {
		channel.ChannelInfo.MultiKeyStatusList[keyIndex] = status
		if channel.ChannelInfo.MultiKeyDisabledReason == nil {
			channel.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
		}
		if channel.ChannelInfo.MultiKeyDisabledTime == nil {
			channel.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
		}
		channel.ChannelInfo.MultiKeyDisabledReason[keyIndex] = reason
		channel.ChannelInfo.MultiKeyDisabledTime[keyIndex] = common.GetTimestamp()
	}
	channel.RecalculateMultiKeyStatus()
	return true
}

// UpdateChannelStatus resolves the current key and persists health plus routing ability atomically.
func UpdateChannelStatus(channelId int, usingKey string, status int, reason string) bool {
	return updateChannelStatus(channelId, usingKey, status, reason, false)
}

// RecoverAutoDisabledChannel only recovers a channel or key still eligible after a successful probe.
func RecoverAutoDisabledChannel(channelId int, usingKey string) bool {
	return updateChannelStatus(channelId, usingKey, common.ChannelStatusEnabled, "", true)
}

func updateChannelStatus(channelId int, usingKey string, status int, reason string, recovering bool) bool {
	// SQLite 不支持行锁；进程内串行化也避免关闭内存缓存时丢失密钥状态更新。
	channelStatusLock.Lock()
	defer channelStatusLock.Unlock()
	changed := false
	err := withLockedChannel(channelId, func(tx *gorm.DB, channel *Channel) error {
		if recovering {
			if channel.HasManualChannelOverride() {
				return nil
			}
			if channel.ChannelInfo.IsMultiKey {
				index := slices.Index(channel.GetKeys(), usingKey)
				if usingKey == "" || index < 0 || channel.ChannelInfo.MultiKeyStatusList[index] != common.ChannelStatusAutoDisabled {
					return nil
				}
			} else if channel.Status != common.ChannelStatusAutoDisabled || channel.Key != usingKey {
				return nil
			}
		}
		beforeStatus := channel.Status
		if channel.ChannelInfo.IsMultiKey {
			if channel.Status == common.ChannelStatusManuallyDisabled && status == common.ChannelStatusAutoDisabled {
				return nil
			}
			// 从锁定的最新记录按密钥内容定位，不能复用请求开始时的下标。
			if !handlerMultiKeyUpdate(channel, usingKey, status, reason) {
				return nil
			}
		} else {
			if channel.Status == status {
				return nil
			}
			info := channel.GetOtherInfo()
			info["status_reason"] = reason
			info["status_time"] = common.GetTimestamp()
			channel.SetOtherInfo(info)
			channel.Status = status
		}
		if err := tx.Model(channel).Select("status", "channel_info", "other_info").Updates(channel).Error; err != nil {
			return err
		}
		if err := updateChannelAbilityStatus(tx, channel, beforeStatus); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		common.SysLog(fmt.Sprintf("failed to update channel status: channel_id=%d, status=%d, error=%v", channelId, status, err))
		return false
	}
	if changed {
		// 数据库提交成功后才发布新缓存，失败写入不会提前改变选路。
		InitChannelCache()
	}
	return changed
}

func EnableChannelByTag(tag string) error {
	channelStatusLock.Lock()
	defer channelStatusLock.Unlock()
	return DB.Transaction(func(tx *gorm.DB) error {
		var channels []Channel
		if err := lockForUpdate(tx).Where("tag = ?", tag).Find(&channels).Error; err != nil {
			return err
		}
		for i := range channels {
			info := channels[i].GetOtherInfo()
			delete(info, "status_reason")
			delete(info, "status_time")
			channels[i].SetOtherInfo(info)
			if err := tx.Model(&Channel{}).Where("id = ?", channels[i].Id).Updates(map[string]any{
				"status":     common.ChannelStatusEnabled,
				"other_info": channels[i].OtherInfo,
			}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&Ability{}).Where("tag = ?", tag).Update("enabled", true).Error
	})
}

func DisableChannelByTag(tag string) error {
	channelStatusLock.Lock()
	defer channelStatusLock.Unlock()
	return DB.Transaction(func(tx *gorm.DB) error {
		var channels []Channel
		if err := lockForUpdate(tx).Where("tag = ?", tag).Find(&channels).Error; err != nil {
			return err
		}
		for i := range channels {
			info := channels[i].GetOtherInfo()
			info["status_reason"] = "tag disabled"
			info["status_time"] = common.GetTimestamp()
			channels[i].SetOtherInfo(info)
			if err := tx.Model(&Channel{}).Where("id = ?", channels[i].Id).Updates(map[string]any{
				"status":     common.ChannelStatusManuallyDisabled,
				"other_info": channels[i].OtherInfo,
			}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&Ability{}).Where("tag = ?", tag).Update("enabled", false).Error
	})
}

func EditChannelByTag(tag string, newTag *string, modelMapping *string, models *string, group *string, priority *int64, weight *uint, paramOverride *string, headerOverride *string) error {
	updateData := Channel{}
	shouldReCreateAbilities := false
	updatedTag := tag
	var normalizedSettings map[int]*string
	// 如果 newTag 不为空且不等于 tag，则更新 tag
	if newTag != nil && *newTag != tag {
		updateData.Tag = newTag
		updatedTag = *newTag
	}
	if modelMapping != nil {
		updateData.ModelMapping = modelMapping
	}
	if models != nil && *models != "" {
		shouldReCreateAbilities = true
		updateData.Models = *models
		channels, err := GetChannelsByTag(tag, false, false)
		if err != nil {
			return err
		}
		normalizedSettings = make(map[int]*string, len(channels))
		for _, channel := range channels {
			channel.Models = *models
			if err := channel.ValidateSettings(); err != nil {
				return err
			}
			normalizedSettings[channel.Id] = channel.Setting
		}
	}
	if group != nil && *group != "" {
		shouldReCreateAbilities = true
		updateData.Group = *group
	}
	if priority != nil {
		updateData.Priority = priority
	}
	if weight != nil {
		updateData.Weight = weight
	}
	if paramOverride != nil {
		updateData.ParamOverride = paramOverride
	}
	if headerOverride != nil {
		updateData.HeaderOverride = headerOverride
	}

	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Channel{}).Where("tag = ?", tag).Updates(updateData).Error; err != nil {
			return err
		}
		for channelID, setting := range normalizedSettings {
			if err := tx.Model(&Channel{}).Where("id = ?", channelID).Update("setting", setting).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if shouldReCreateAbilities {
		channels, err := GetChannelsByTag(updatedTag, false, false)
		if err == nil {
			for _, channel := range channels {
				err = channel.UpdateAbilities(nil)
				if err != nil {
					common.SysLog(common.LogText("failed to update abilities: channel_id=%d, tag=%s, error=%v", channel.Id, channel.GetTag(), err))
				}
			}
		}
	} else {
		err := UpdateAbilityByTag(tag, newTag, priority, weight)
		if err != nil {
			return err
		}
	}
	return nil
}

func UpdateChannelUsedQuota(id int, quota int) {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeChannelUsedQuota, id, quota)
		return
	}
	updateChannelUsedQuota(id, quota)
}

func updateChannelUsedQuota(id int, quota int) {
	err := DB.Model(&Channel{}).Where("id = ?", id).Update("used_quota", gorm.Expr("used_quota + ?", quota)).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update channel used quota: channel_id=%d, delta_quota=%d, error=%v", id, quota, err))
	}
}

func DeleteChannelByStatus(status int64) (int64, error) {
	result := DB.Where("status = ?", status).Delete(&Channel{})
	return result.RowsAffected, result.Error
}

func DeleteDisabledChannel() (int64, error) {
	result := DB.Where("status = ? or status = ?", common.ChannelStatusAutoDisabled, common.ChannelStatusManuallyDisabled).Delete(&Channel{})
	return result.RowsAffected, result.Error
}

func GetPaginatedTags(offset int, limit int) ([]*string, error) {
	return GetPaginatedChannelTags(DB.Model(&Channel{}), offset, limit)
}

func GetPaginatedChannelTags(query *gorm.DB, offset int, limit int) ([]*string, error) {
	var tags []*string
	err := query.
		Select("DISTINCT tag").
		Where("tag is not null AND tag != ''").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "tag"}}).
		Offset(offset).
		Limit(limit).
		Find(&tags).Error
	return tags, err
}

func SearchTags(keyword string, group string, model string, idSort bool) ([]*string, error) {
	var tags []*string
	modelsCol := "`models`"

	// 如果是 PostgreSQL，使用双引号
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		modelsCol = `"models"`
	}

	baseURLCol := "`base_url`"
	// 如果是 PostgreSQL，使用双引号
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		baseURLCol = `"base_url"`
	}

	order := "priority desc"
	if idSort {
		order = "id desc"
	}

	// 构造基础查询
	baseQuery := DB.Model(&Channel{}).Omit("key")

	// 构造WHERE子句
	whereClause := "(id = ? OR name LIKE ? OR " + commonKeyCol + " = ? OR " + baseURLCol + " LIKE ?) AND " + modelsCol + " LIKE ?"
	args := []any{common.String2Int(keyword), "%" + keyword + "%", keyword, "%" + keyword + "%", "%" + model + "%"}
	baseQuery = ApplyChannelGroupFilter(baseQuery.Where(whereClause, args...), group)

	subQuery := baseQuery.
		Select("tag").
		Where("tag != ''").
		Order(order)

	err := DB.Table("(?) as sub", subQuery).
		Select("DISTINCT tag").
		Find(&tags).Error

	if err != nil {
		return nil, err
	}

	return tags, nil
}

func (channel *Channel) ValidateSettings() error {
	channelParams := &dto.ChannelSettings{}
	if channel.Setting != nil && *channel.Setting != "" {
		if gjson.Get(*channel.Setting, "history_turn_limit").Exists() {
			return fmt.Errorf("history_turn_limit must be configured in channel settings")
		}
		if len(*channel.Setting) > dto.MaxChannelSettingBytes {
			return fmt.Errorf("channel settings cannot exceed 64 KiB")
		}
		err := common.Unmarshal([]byte(*channel.Setting), channelParams)
		if err != nil {
			return err
		}
	}
	if _, err := common.ParseProxyURLStrict(channelParams.Proxy); err != nil {
		return fmt.Errorf("invalid channel proxy: %w", err)
	}
	if err := channelParams.ValidateHTTPTransport(); err != nil {
		return err
	}
	if err := channelParams.ValidateAgentHeaderPreset(); err != nil {
		return err
	}
	if err := channelParams.ValidateSystemPrompts(); err != nil {
		return err
	}
	if channelParams.ModelInputModalities != nil {
		// Channel-level declarations only apply to models that remain enabled on this channel.
		filtered := channelParams.ModelInputModalities.FilterForModels(channel.GetModels())
		if err := filtered.Validate(); err != nil {
			return err
		}
		setting := []byte(*channel.Setting)
		var err error
		if len(filtered) == 0 {
			setting, err = sjson.DeleteBytes(setting, "model_input_modalities")
		} else {
			normalized, marshalErr := common.Marshal(filtered.Normalized())
			if marshalErr != nil {
				return marshalErr
			}
			setting, err = sjson.SetRawBytes(setting, "model_input_modalities", normalized)
		}
		if err != nil {
			return err
		}
		normalizedSetting := string(setting)
		channel.Setting = &normalizedSetting
	}
	if err := channelParams.ValidateContextFallbacks(); err != nil {
		return err
	}
	if channelParams.ProtocolPolicy != nil {
		if channel.Type != constant.ChannelTypeOpenAI {
			return fmt.Errorf("protocol policy is only available for standard compatible channels")
		}
		if channelParams.PassThroughBodyEnabled && channelParams.ProtocolPolicy.HasNormalizedCapability() {
			return fmt.Errorf("normalized protocol handling conflicts with request body pass-through")
		}
		if channelParams.PassThroughBodyEnabled && channelParams.ProtocolPolicy.AutoConvert {
			return fmt.Errorf("protocol auto conversion conflicts with request body pass-through")
		}
		if err := channelParams.ProtocolPolicy.Validate(); err != nil {
			return err
		}
	}
	channelOtherSettings := &dto.ChannelOtherSettings{}
	if channel.OtherSettings != "" {
		err := common.UnmarshalJsonStr(channel.OtherSettings, channelOtherSettings)
		if err != nil {
			return err
		}
	}
	if err := channelOtherSettings.ValidateInputPolicies(channel.OtherSettings); err != nil {
		return err
	}
	if err := channelOtherSettings.ValidateToolLossPolicy(); err != nil {
		return err
	}
	if channel.Type == constant.ChannelTypeAdvancedCustom {
		if channelOtherSettings.AdvancedCustom == nil {
			return fmt.Errorf("advanced_custom is required")
		}
	}
	if channelOtherSettings.AdvancedCustom != nil {
		if err := channelOtherSettings.AdvancedCustom.Validate(); err != nil {
			return err
		}
	}
	if channelOtherSettings.AutoDisableOverride != nil && hasChannelAutoDisableThresholdFields(channel.OtherSettings) {
		if err := validateChannelAutoDisableOverride(*channelOtherSettings.AutoDisableOverride); err != nil {
			return err
		}
	}
	if channelOtherSettings.MultiKeyAutoDisableOverride != nil {
		value := channelOtherSettings.MultiKeyAutoDisableOverride
		if _, err := operation_setting.ValidateMultiKeyAutoDisableSetting(value.TemporaryStatusCodes, value.PersistentStatusCodes, value.TemporaryDisableMinutes); err != nil {
			return fmt.Errorf("multi_key_auto_disable_override: %w", err)
		}
	}
	return nil
}

// hasChannelAutoDisableThresholdFields detects whether the persisted object uses the new threshold names.
func hasChannelAutoDisableThresholdFields(rawSettings string) bool {
	var settings map[string]interface{}
	if err := common.UnmarshalJsonStr(rawSettings, &settings); err != nil {
		return false
	}
	rawOverride, ok := settings["auto_disable_override"].(map[string]interface{})
	if !ok {
		return false
	}
	_, hasSampleSize := rawOverride["sample_size"]
	_, hasMinimumSampleSize := rawOverride["minimum_sample_size"]
	return hasSampleSize && hasMinimumSampleSize
}

// validateChannelAutoDisableOverride validates a complete per-channel threshold override.
func validateChannelAutoDisableOverride(value dto.ChannelAutoDisableOverride) error {
	if value.SampleSize < operation_setting.ChannelAutoDisableMinSampleSize || value.SampleSize > operation_setting.ChannelAutoDisableMaxSampleSize {
		return fmt.Errorf("auto_disable_override.sample_size must be between %d and %d", operation_setting.ChannelAutoDisableMinSampleSize, operation_setting.ChannelAutoDisableMaxSampleSize)
	}
	if value.MinimumSampleSize < operation_setting.ChannelAutoDisableMinMinimumSamples || value.MinimumSampleSize > value.SampleSize {
		return fmt.Errorf("auto_disable_override.minimum_sample_size must be between %d and sample_size", operation_setting.ChannelAutoDisableMinMinimumSamples)
	}
	if value.ErrorRatePercent < operation_setting.ChannelAutoDisableMinErrorRate || value.ErrorRatePercent > operation_setting.ChannelAutoDisableMaxErrorRate {
		return fmt.Errorf("auto_disable_override.error_rate_percent must be between %d and %d", operation_setting.ChannelAutoDisableMinErrorRate, operation_setting.ChannelAutoDisableMaxErrorRate)
	}
	if value.DisableMinutes < operation_setting.ChannelAutoDisableMinDisableMinutes || value.DisableMinutes > operation_setting.ChannelAutoDisableMaxDisableMinutes {
		return fmt.Errorf("auto_disable_override.disable_minutes must be between %d and %d", operation_setting.ChannelAutoDisableMinDisableMinutes, operation_setting.ChannelAutoDisableMaxDisableMinutes)
	}
	return nil
}

// ReadSetting decodes a snapshot for candidate checks, which can hold the cache read lock.
func (channel *Channel) ReadSetting() (dto.ChannelSettings, error) {
	setting := dto.ChannelSettings{}
	if channel.Setting == nil || *channel.Setting == "" {
		return setting, nil
	}
	err := common.Unmarshal([]byte(*channel.Setting), &setting)
	return setting, err
}

func (channel *Channel) GetSetting() dto.ChannelSettings {
	setting, err := channel.ReadSetting()
	if err != nil {
		common.SysLog(common.LogText("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
		channel.Setting = nil // 清空设置以避免后续错误
		_ = DB.Model(&Channel{}).Where("id = ?", channel.Id).Update("setting", nil).Error
	}
	return setting
}

func (channel *Channel) SetSetting(setting any) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.Setting = common.GetPointer[string](string(settingBytes))
}

func (channel *Channel) GetOtherSettings() dto.ChannelOtherSettings {
	setting, err := channel.ReadOtherSettings()
	if err != nil {
		common.SysLog(common.LogText("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
		channel.OtherSettings = "{}" // 清空设置以避免后续错误
		_ = DB.Model(&Channel{}).Where("id = ?", channel.Id).Update("settings", "{}").Error
	}
	return setting
}

// ReadOtherSettings applies any preset while leaving stored settings untouched.
func (channel *Channel) ReadOtherSettings() (dto.ChannelOtherSettings, error) {
	setting := dto.ChannelOtherSettings{}
	var err error
	if channel.OtherSettings != "" {
		err = common.UnmarshalJsonStr(channel.OtherSettings, &setting)
	}
	if preset := common.GetAdvancedCustomPreset(channel.Type); preset != nil {
		// The model package keeps its API DTO independent from relaykit; copy the
		// preset fields across the module boundary explicitly.
		converted := &dto.AdvancedCustomConfig{Routes: make([]dto.AdvancedCustomRoute, 0, len(preset.Routes))}
		for _, route := range preset.Routes {
			convertedRoute := dto.AdvancedCustomRoute{
				IncomingPath: route.IncomingPath,
				UpstreamPath: route.UpstreamPath,
				Converter:    route.Converter,
				Models:       append([]string(nil), route.Models...),
			}
			if route.Auth != nil {
				convertedRoute.Auth = &dto.AdvancedCustomRouteAuth{Type: route.Auth.Type, Name: route.Auth.Name, Value: route.Auth.Value}
			}
			converted.Routes = append(converted.Routes, convertedRoute)
		}
		setting.AdvancedCustom = converted
	}
	return setting, err
}

func (channel *Channel) SetOtherSettings(setting any) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.OtherSettings = string(settingBytes)
}

func (channel *Channel) GetParamOverride() map[string]any {
	paramOverride := make(map[string]any)
	if channel.ParamOverride != nil && *channel.ParamOverride != "" {
		err := common.Unmarshal([]byte(*channel.ParamOverride), &paramOverride)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal param override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return paramOverride
}

func (channel *Channel) GetHeaderOverride() map[string]any {
	headerOverride := make(map[string]any)
	if channel.HeaderOverride != nil && *channel.HeaderOverride != "" {
		err := common.Unmarshal([]byte(*channel.HeaderOverride), &headerOverride)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal header override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return headerOverride
}

func GetChannelsByIds(ids []int) ([]*Channel, error) {
	var channels []*Channel
	err := DB.Where("id in (?)", ids).Find(&channels).Error
	return channels, err
}

func BatchSetChannelTag(ids []int, tag *string) error {
	// 开启事务
	tx := DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}

	// 更新标签
	err := tx.Model(&Channel{}).Where("id in (?)", ids).Update("tag", tag).Error
	if err != nil {
		tx.Rollback()
		return err
	}

	// update ability status
	channels, err := GetChannelsByIds(ids)
	if err != nil {
		tx.Rollback()
		return err
	}

	for _, channel := range channels {
		err = channel.UpdateAbilities(tx)
		if err != nil {
			tx.Rollback()
			return err
		}
	}

	// 提交事务
	return tx.Commit().Error
}

// CountAllChannels returns total channels in DB
func CountAllChannels() (int64, error) {
	var total int64
	err := DB.Model(&Channel{}).Count(&total).Error
	return total, err
}

// CountAllTags returns number of non-empty distinct tags
func CountAllTags() (int64, error) {
	return CountChannelTags(DB.Model(&Channel{}))
}

func CountChannelTags(query *gorm.DB) (int64, error) {
	var total int64
	err := query.Where("tag is not null AND tag != ''").Distinct("tag").Count(&total).Error
	return total, err
}

// Get channels of specified type with pagination
func GetChannelsByType(startIdx int, num int, idSort bool, channelType int) ([]*Channel, error) {
	var channels []*Channel
	order := "priority desc"
	if idSort {
		order = "id desc"
	}
	err := DB.Where("type = ?", channelType).Order(order).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	return channels, err
}

// Count channels of specific type
func CountChannelsByType(channelType int) (int64, error) {
	var count int64
	err := DB.Model(&Channel{}).Where("type = ?", channelType).Count(&count).Error
	return count, err
}

// Return map[type]count for all channels
func CountChannelsGroupByType() (map[int64]int64, error) {
	type result struct {
		Type  int64 `gorm:"column:type"`
		Count int64 `gorm:"column:count"`
	}
	var results []result
	err := DB.Model(&Channel{}).Select("type, count(*) as count").Group("type").Find(&results).Error
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int64)
	for _, r := range results {
		counts[r.Type] = r.Count
	}
	return counts, nil
}
