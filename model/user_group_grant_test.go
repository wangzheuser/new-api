package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestManualGroupChangeKeepsSubscriptionTransitions(t *testing.T) {
	truncateTables(t)
	user := &User{Username: "manual_round", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	plan := &SubscriptionPlan{Id: 9872, Title: "VIP", Currency: "USD", DurationUnit: SubscriptionDurationHour, DurationValue: 1,
		RepeatPurchaseMode: SubscriptionRepeatPurchaseIndependent, UpgradeGroup: "vip", DowngradeGroup: "default"}
	var first, second *SubscriptionApplyResult
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) (err error) {
		first, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NoError(t, DB.First(user, user.Id).Error)
	assert.Equal(t, "vip", user.Group)
	user.Group = "manual"
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error { return user.EditWithTx(tx, false) }))
	user.Group = "vip"
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error { return user.EditWithTx(tx, false) }))
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) (err error) {
		second, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NoError(t, DB.Model(&UserSubscription{}).Where("id IN ?", []int{first.Subscription.Id, second.Subscription.Id}).Update("end_time", GetDBTimestamp()-1).Error)
	require.NoError(t, ReconcileDueUserSubscriptions(user.Id))
	require.NoError(t, DB.First(user, user.Id).Error)
	assert.Equal(t, "default", user.Group)
	assert.Empty(t, first.Subscription.GrantGroups)
}

func TestSubscriptionGroupBoundaryTransitions(t *testing.T) {
	for _, nextUpgrade := range []string{"", "svip"} {
		t.Run(nextUpgrade, func(t *testing.T) {
			truncateTables(t)
			now := GetDBTimestamp()
			user := &User{Username: "group_boundary", Group: "manual", Status: common.UserStatusEnabled}
			require.NoError(t, DB.Create(user).Error)
			ending := &UserSubscription{UserId: user.Id, PlanId: 1, Status: "active", StartTime: now - 60, EndTime: now,
				UpgradeGroup: "vip", DowngradeGroup: "default", GroupOnEnd: "default"}
			require.NoError(t, DB.Create(ending).Error)
			if nextUpgrade != "" {
				require.NoError(t, DB.Create(&UserSubscription{UserId: user.Id, PlanId: 2, Status: "scheduled", StartTime: now, EndTime: now + 3600, UpgradeGroup: nextUpgrade}).Error)
			}
			_, _, _, err := reconcileDueSubscriptionsForUser(user.Id, now)
			require.NoError(t, err)
			require.NoError(t, DB.First(user, user.Id).Error)
			if nextUpgrade == "" {
				assert.Equal(t, "default", user.Group)
			} else {
				assert.Equal(t, nextUpgrade, user.Group)
				var next UserSubscription
				require.NoError(t, DB.Where("user_id = ? AND status = ?", user.Id, "active").First(&next).Error)
				assert.Equal(t, "default", next.GroupOnEnd)
			}
			require.NoError(t, DB.Model(user).Update("group", "later-manual").Error)
			_, _, _, err = reconcileDueSubscriptionsForUser(user.Id, now)
			require.NoError(t, err)
			require.NoError(t, DB.First(user, user.Id).Error)
			assert.Equal(t, "later-manual", user.Group)
		})
	}
}

func TestAdminEndsDueSubscriptionAppliesGroupTransitionOnce(t *testing.T) {
	for _, archive := range []bool{false, true} {
		truncateTables(t)
		now := GetDBTimestamp()
		username := "admin_due_cancel"
		if archive {
			username = "admin_due_archive"
		}
		user := &User{Username: username, AffCode: username, Group: "manual", Status: common.UserStatusEnabled}
		require.NoError(t, DB.Create(user).Error)
		sub := &UserSubscription{UserId: user.Id, PlanId: 1, Status: "active", StartTime: now - 60, EndTime: now - 1,
			UpgradeGroup: "vip", GroupOnEnd: "default"}
		require.NoError(t, DB.Create(sub).Error)
		if archive {
			_, err := AdminDeleteUserSubscription(sub.Id)
			require.NoError(t, err)
		} else {
			_, err := AdminInvalidateUserSubscription(sub.Id)
			require.NoError(t, err)
		}
		require.NoError(t, DB.First(user, user.Id).Error)
		assert.Equal(t, "default", user.Group)
		require.NoError(t, DB.First(sub, sub.Id).Error)
		assert.Equal(t, now-1, sub.EndTime)
		require.NoError(t, DB.Model(user).Update("group", "later-manual").Error)
		_, err := AdminDeleteUserSubscription(sub.Id)
		require.NoError(t, err)
		require.NoError(t, DB.First(user, user.Id).Error)
		assert.Equal(t, "later-manual", user.Group)
	}
}

// TestUserGroupGrantLifecycle verifies manual grants and subscription snapshots form one active union.
func TestUserGroupGrantLifecycle(t *testing.T) {
	truncateTables(t)
	now := GetDBTimestamp()
	user := &User{Id: 9801, Username: "grant_user", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	require.NoError(t, DB.Create(&[]UserGroupGrant{
		{UserId: user.Id, GroupName: "manual-permanent", ExpiresAt: 0},
		{UserId: user.Id, GroupName: "manual-active", ExpiresAt: now + 3600},
		{UserId: user.Id, GroupName: "manual-expired", ExpiresAt: now - 1}}).Error)
	require.NoError(t, DB.Create(&UserSubscription{
		Id:         9802,
		UserId:     user.Id,
		PlanId:     1,
		Status:     "active",
		StartTime:  now - 60,
		EndTime:    now + 3600,
		QuotaScope: SubscriptionQuotaGroups, GrantGroups: GroupNames{"legacy-subscription", "subscription-b", " subscription-a ", "subscription-a"},
	}).Error)
	require.NoError(t, DB.Create(&UserSubscription{
		Id:          9803,
		UserId:      user.Id,
		PlanId:      2,
		Status:      "cancelled",
		StartTime:   now - 60,
		EndTime:     now + 3600,
		GrantGroups: GroupNames{"cancelled-subscription"},
	}).Error)

	groups, err := GetActiveUserGrantedGroups(user.Id)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"legacy-subscription",
		"manual-active",
		"manual-permanent",
		"subscription-a",
		"subscription-b",
	}, groups)

	current, err := GetUserGroupGrants(user.Id)
	require.NoError(t, err)
	_, _, err = ReplaceUserGroupGrants(user.Id, "stale", nil)
	require.Error(t, err)
	_, _, err = ReplaceUserGroupGrants(user.Id, UserGroupGrantRevision(current), nil)
	require.NoError(t, err)
	manualGrants, err := GetUserGroupGrants(user.Id)
	require.NoError(t, err)
	require.Empty(t, manualGrants)
}

// TestSubscriptionGrantGroupsSnapshotAndMerge verifies purchase snapshots and merge modes preserve group access.
func TestSubscriptionGrantGroupsSnapshotAndMerge(t *testing.T) {
	truncateTables(t)
	user := &User{Id: 9811, Username: "grant_subscription_user", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	plan := &SubscriptionPlan{
		Id:                 9812,
		Title:              "Grant plan",
		Currency:           "USD",
		DurationUnit:       SubscriptionDurationHour,
		DurationValue:      1,
		RepeatPurchaseMode: SubscriptionRepeatPurchaseExtendTime,
		QuotaScope:         SubscriptionQuotaGroupsAndGeneral, GrantGroups: GroupNames{"group-b", " group-a ", "group-a"},
	}

	var first *SubscriptionApplyResult
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		var err error
		first, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NotNil(t, first)
	assert.Equal(t, GroupNames{"group-a", "group-b"}, first.Subscription.GrantGroups)

	plan.GrantGroups = GroupNames{"group-c"}
	var second *SubscriptionApplyResult
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		var err error
		second, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NotNil(t, second)
	assert.Equal(t, SubscriptionApplyActionCreated, second.Action)
	assert.Equal(t, GroupNames{"group-c"}, second.Subscription.GrantGroups)
}

// TestSubscriptionUpgradeConflictAndRequestReconciliation verifies the single-upgrade invariant and lazy expiry.
func TestSubscriptionUpgradeConflictAndRequestReconciliation(t *testing.T) {
	truncateTables(t)
	user := &User{Id: 9821, Username: "upgrade_user", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	vipPlan := &SubscriptionPlan{
		Id: 9822, Title: "VIP", Currency: "USD", DurationUnit: SubscriptionDurationHour, DurationValue: 1,
		RepeatPurchaseMode: SubscriptionRepeatPurchaseIndependent, UpgradeGroup: "vip",
	}
	svipPlan := &SubscriptionPlan{
		Id: 9823, Title: "SVIP", Currency: "USD", DurationUnit: SubscriptionDurationHour, DurationValue: 1,
		RepeatPurchaseMode: SubscriptionRepeatPurchaseIndependent, UpgradeGroup: "svip",
	}

	var vipResult *SubscriptionApplyResult
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		var err error
		vipResult, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, vipPlan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NotNil(t, vipResult)
	err := DB.Transaction(func(tx *gorm.DB) error {
		_, err := CreateUserSubscriptionFromPlanTx(tx, user.Id, svipPlan, SubscriptionApplyOptions{Source: "admin"})
		return err
	})
	require.ErrorContains(t, err, "分组升级 vip")

	require.NoError(t, DB.Model(&UserSubscription{}).Where("id = ?", vipResult.Subscription.Id).
		Updates(map[string]interface{}{"end_time": GetDBTimestamp() - 1, "status": "active"}).Error)
	require.NoError(t, ReconcileDueUserSubscriptions(user.Id))
	group, err := GetUserGroup(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "default", group)
	var subscription UserSubscription
	require.NoError(t, DB.First(&subscription, vipResult.Subscription.Id).Error)
	assert.Equal(t, "expired", subscription.Status)
}

// TestSubscriptionGrantGroupsFundEveryGrantedScope verifies multi-group snapshots share subscription quota.
func TestSubscriptionGrantGroupsFundEveryGrantedScope(t *testing.T) {
	truncateTables(t)
	now := GetDBTimestamp()
	user := &User{Id: 9831, Username: "grant_scope_user", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	allowOverflow := false
	plan := &SubscriptionPlan{
		Id: 9832, Title: "Multi group", Currency: "USD", DurationUnit: SubscriptionDurationHour, DurationValue: 1,
		Enabled: true, TotalAmount: 100, QuotaScope: SubscriptionQuotaGroupsAndGeneral, GrantGroups: GroupNames{"group-a", "group-b"}, AllowWalletOverflow: &allowOverflow,
	}
	require.NoError(t, DB.Create(plan).Error)
	subscription := &UserSubscription{
		Id: 9833, UserId: user.Id, PlanId: plan.Id, Status: "active", StartTime: now - 60, EndTime: now + 3600,
		AmountTotal: 100, QuotaScope: SubscriptionQuotaGroupsAndGeneral, GrantGroups: GroupNames{"group-a", "group-b"}, AllowWalletOverflow: false,
	}
	require.NoError(t, DB.Create(subscription).Error)

	for _, group := range []string{"", "group-a", "group-b"} {
		active, err := HasActiveUserSubscriptionForGroup(user.Id, group)
		require.NoError(t, err)
		assert.True(t, active, group)
	}
	active, err := HasActiveUserSubscriptionForGroup(user.Id, "group-c")
	require.NoError(t, err)
	assert.False(t, active)

	result, err := PreConsumeUserSubscriptionForGroup("grant-scope-request", user.Id, "model", 0, 10, "group-b")
	require.NoError(t, err)
	assert.Equal(t, subscription.Id, result.UserSubscriptionId)
	allow, err := UserActiveSubscriptionsAllowWalletOverflowForGroup(user.Id, "group-b")
	require.NoError(t, err)
	assert.False(t, allow)
}

// TestOverlappingSameUpgradeRestoresOriginalGroup verifies parallel upgrades share one base snapshot.
func TestOverlappingSameUpgradeRestoresOriginalGroup(t *testing.T) {
	truncateTables(t)
	user := &User{Id: 9841, Username: "parallel_upgrade_user", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, DB.Create(user).Error)
	plan := &SubscriptionPlan{
		Id: 9842, Title: "VIP", Currency: "USD", DurationUnit: SubscriptionDurationHour, DurationValue: 1,
		RepeatPurchaseMode: SubscriptionRepeatPurchaseIndependent, UpgradeGroup: "vip",
	}

	var first, second *SubscriptionApplyResult
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		var err error
		first, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		var err error
		second, err = CreateUserSubscriptionFromPlanTx(tx, user.Id, plan, SubscriptionApplyOptions{Source: "admin"})
		return err
	}))
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Equal(t, "default", first.Subscription.GroupOnEnd)
	assert.Equal(t, "default", second.Subscription.GroupOnEnd)

	now := GetDBTimestamp()
	require.NoError(t, DB.Model(&UserSubscription{}).Where("id = ?", first.Subscription.Id).
		Update("end_time", now-1).Error)
	require.NoError(t, ReconcileDueUserSubscriptions(user.Id))
	group, err := GetUserGroup(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "vip", group)

	require.NoError(t, DB.Model(&UserSubscription{}).Where("id = ?", second.Subscription.Id).
		Update("end_time", now-1).Error)
	require.NoError(t, ReconcileDueUserSubscriptions(user.Id))
	group, err = GetUserGroup(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "default", group)
}

// TestUnrelatedExpiryDoesNotReplayHistoricalDowngrade verifies old transitions are not applied twice.
func TestUnrelatedExpiryDoesNotReplayHistoricalDowngrade(t *testing.T) {
	truncateTables(t)
	now := GetDBTimestamp()
	user := &User{Id: 9851, Username: "historical_downgrade_user", Status: common.UserStatusEnabled, Group: "manual-current"}
	require.NoError(t, DB.Create(user).Error)
	require.NoError(t, DB.Create(&[]UserSubscription{
		{Id: 9852, UserId: user.Id, PlanId: 1, Status: "expired", StartTime: now - 7200, EndTime: now - 3600, UpgradeGroup: "vip", DowngradeGroup: "legacy-target"},
		{Id: 9853, UserId: user.Id, PlanId: 2, Status: "active", StartTime: now - 60, EndTime: now - 1, GrantGroups: GroupNames{"group-a"}},
	}).Error)

	require.NoError(t, ReconcileDueUserSubscriptions(user.Id))
	group, err := GetUserGroup(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "manual-current", group)
}
