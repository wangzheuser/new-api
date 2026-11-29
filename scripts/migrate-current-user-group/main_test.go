package main

import (
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCurrentUserGroupMigration(t *testing.T) {
	var db *gorm.DB
	var err error
	if dsn := os.Getenv("NEW_API_MIGRATION_TEST_SQL_DSN"); dsn != "" {
		t.Setenv("SQL_DSN", dsn)
		db, err = openDatabase()
	} else {
		db, err = gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	}
	require.NoError(t, err)
	versionQuery := "SELECT version()"
	if db.Dialector.Name() == "sqlite" {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("database=%s version=%s", db.Dialector.Name(), version)
	require.NoError(t, db.Migrator().DropTable(&checkpoint{}, "user_subscriptions", "users"))
	t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable(&checkpoint{}, "user_subscriptions", "users")) })
	require.NoError(t, db.Table("users").AutoMigrate(&sourceUser{}))
	require.NoError(t, db.AutoMigrate(&sourceSubscription{}))
	require.NoError(t, db.Table("users").Create(&[]sourceUser{
		{ID: 1, Group: "default", SubscriptionGroup: "vip"},
		{ID: 2, Group: "manual-after-expiry", SubscriptionGroup: "vip"},
		{ID: 3, Group: "default"},
	}).Error)
	require.NoError(t, db.Create(&[]sourceSubscription{
		{ID: 11, UserID: 1, Status: "active", StartTime: 10, EndTime: 100, UpgradeGroup: "vip", DowngradeGroup: "free", PrevUserGroup: "default"},
		{ID: 12, UserID: 2, Status: "active", StartTime: 10, EndTime: 100, UpgradeGroup: "vip", DowngradeGroup: "free", PrevUserGroup: "default"},
	}).Error)
	require.NoError(t, migrate(db, false, 50))
	var before sourceUser
	require.NoError(t, db.Table("users").First(&before, 1).Error)
	assert.Equal(t, "default", before.Group)
	// Recover a checkpoint after data updates and one committed DDL step.
	plans, err := planConversions(db, 50)
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&checkpoint{}))
	for _, plan := range plans {
		payload, err := common.Marshal(plan)
		require.NoError(t, err)
		require.NoError(t, db.Create(&checkpoint{UserID: plan.UserID, Payload: string(payload)}).Error)
		require.NoError(t, db.Table("users").Where("id = ?", plan.UserID).Update("group", plan.CurrentGroup).Error)
	}
	require.NoError(t, db.Migrator().DropColumn(&sourceUser{}, "subscription_group"))
	require.NoError(t, migrate(db, true, 50))
	require.NoError(t, migrate(db, true, 50))
	for _, id := range []int{1, 2} {
		var group string
		require.NoError(t, db.Table("users").Where("id = ?", id).Pluck("group", &group).Error)
		assert.Equal(t, "vip", group)
	}
	var target string
	require.NoError(t, db.Table("user_subscriptions").Where("id = ?", 11).Pluck("group_on_end", &target).Error)
	assert.Equal(t, "free", target)
	require.NoError(t, db.Table("user_subscriptions").Where("id = ?", 12).Pluck("group_on_end", &target).Error)
	assert.Equal(t, "manual-after-expiry", target)
	assert.False(t, db.Migrator().HasColumn("users", "subscription_group"))
	assert.False(t, db.Migrator().HasColumn("user_subscriptions", "prev_user_group"))
	assert.False(t, db.Migrator().HasTable(&checkpoint{}))
}
