package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type sourceUser struct {
	ID                int
	Group             string
	SubscriptionGroup string
}

func (sourceUser) TableName() string { return "users" }

type sourceSubscription struct {
	ID, UserID                   int
	Status                       string
	StartTime, EndTime           int64
	UpgradeGroup, DowngradeGroup string
	PrevUserGroup                string
	GroupOnEnd                   string `gorm:"type:varchar(64);default:''"`
}

func (sourceSubscription) TableName() string { return "user_subscriptions" }

// The checkpoint survives interrupted DDL and is removed after final verification.
type checkpoint struct {
	UserID  int    `gorm:"primaryKey;autoIncrement:false"`
	Payload string `gorm:"type:text;not null"`
}

func (checkpoint) TableName() string { return "current_user_group_migration" }

type conversion struct {
	UserID        int
	CurrentGroup  string
	Subscriptions []sourceSubscription
}

func main() {
	apply := flag.Bool("apply", false, "convert an offline database after verifying its backup")
	flag.Parse()
	db, err := openDatabase()
	if err == nil {
		err = migrate(db, *apply, time.Now().Unix())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func openDatabase() (*gorm.DB, error) {
	dsn := os.Getenv("SQL_DSN")
	var driver gorm.Dialector
	switch {
	case dsn == "":
		path := os.Getenv("SQLITE_PATH")
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("SQLITE_PATH must name an existing database file")
		}
		driver = sqlite.Open(path)
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
	default:
		driver = mysql.Open(dsn)
	}
	db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, errors.New("cannot connect to the selected database")
	}
	return db, nil
}

func planConversions(db *gorm.DB, now int64) ([]conversion, error) {
	var users []sourceUser
	if err := db.Table("users").Find(&users).Error; err != nil {
		return nil, err
	}
	var subscriptions []sourceSubscription
	if err := db.Select("id", "user_id", "status", "start_time", "end_time", "upgrade_group", "downgrade_group", "prev_user_group").Find(&subscriptions).Error; err != nil {
		return nil, err
	}
	byUser := make(map[int][]sourceSubscription)
	for _, sub := range subscriptions {
		byUser[sub.UserID] = append(byUser[sub.UserID], sub)
	}
	plans := make([]conversion, 0, len(users))
	for _, user := range users {
		plan := conversion{UserID: user.ID, CurrentGroup: user.Group}
		upgrade := ""
		for _, sub := range byUser[user.ID] {
			if sub.Status != "active" || sub.StartTime > now || sub.EndTime <= now {
				continue
			}
			if sub.UpgradeGroup == "" && sub.DowngradeGroup == "" {
				continue
			}
			sub.GroupOnEnd = user.Group
			if sub.PrevUserGroup == user.Group && sub.DowngradeGroup != "" {
				sub.GroupOnEnd = sub.DowngradeGroup
			}
			if sub.GroupOnEnd == "" {
				return nil, fmt.Errorf("user %d subscription %d has no determinable end group", user.ID, sub.ID)
			}
			if sub.UpgradeGroup != "" {
				if upgrade != "" && upgrade != sub.UpgradeGroup {
					return nil, fmt.Errorf("user %d has conflicting active upgrades", user.ID)
				}
				upgrade = sub.UpgradeGroup
			}
			if len(plan.Subscriptions) > 0 && plan.Subscriptions[0].GroupOnEnd != sub.GroupOnEnd {
				return nil, fmt.Errorf("user %d has conflicting active end groups", user.ID)
			}
			plan.Subscriptions = append(plan.Subscriptions, sub)
		}
		if user.SubscriptionGroup != upgrade {
			return nil, fmt.Errorf("user %d has an unreconciled subscription group; reconcile with the source version before freezing", user.ID)
		}
		if upgrade != "" {
			plan.CurrentGroup = upgrade
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func migrate(db *gorm.DB, apply bool, now int64) error {
	m := db.Migrator()
	if !m.HasTable("users") || !m.HasTable("user_subscriptions") {
		return errors.New("expected existing users and user_subscriptions tables")
	}
	if !m.HasColumn("users", "subscription_group") && !m.HasColumn("user_subscriptions", "prev_user_group") && m.HasColumn("user_subscriptions", "group_on_end") {
		fmt.Println("current-user-group schema verified; conversion already complete")
		if apply && m.HasTable(&checkpoint{}) {
			return m.DropTable(&checkpoint{})
		}
		return nil
	}
	var checkpoints []checkpoint
	if m.HasTable(&checkpoint{}) {
		if err := db.Find(&checkpoints).Error; err != nil {
			return err
		}
	}
	var plans []conversion
	if len(checkpoints) > 0 {
		for _, row := range checkpoints {
			var plan conversion
			if err := common.UnmarshalJsonStr(row.Payload, &plan); err != nil {
				return err
			}
			plans = append(plans, plan)
		}
	} else {
		var err error
		plans, err = planConversions(db, now)
		if err != nil {
			return err
		}
	}
	transitions := 0
	for _, plan := range plans {
		transitions += len(plan.Subscriptions)
	}
	fmt.Printf("preflight users=%d active_group_transitions=%d apply=%t\n", len(plans), transitions, apply)
	if !apply {
		return nil
	}
	if !m.HasColumn("user_subscriptions", "group_on_end") {
		if err := m.AddColumn(&sourceSubscription{}, "GroupOnEnd"); err != nil {
			return err
		}
	}
	if err := db.AutoMigrate(&checkpoint{}); err != nil {
		return err
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if len(checkpoints) == 0 {
			for _, plan := range plans {
				payload, err := common.Marshal(plan)
				if err != nil {
					return err
				}
				if err := tx.Create(&checkpoint{UserID: plan.UserID, Payload: string(payload)}).Error; err != nil {
					return err
				}
			}
		}
		for _, plan := range plans {
			if err := tx.Table("users").Where("id = ?", plan.UserID).Update("group", plan.CurrentGroup).Error; err != nil {
				return err
			}
			for _, sub := range plan.Subscriptions {
				if err := tx.Table("user_subscriptions").Where("id = ?", sub.ID).Update("group_on_end", sub.GroupOnEnd).Error; err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, plan := range plans {
		var group string
		if err := db.Table("users").Where("id = ?", plan.UserID).Pluck("group", &group).Error; err != nil {
			return err
		}
		if group != plan.CurrentGroup {
			return fmt.Errorf("user %d current group verification failed", plan.UserID)
		}
		for _, sub := range plan.Subscriptions {
			var target string
			if err := db.Table("user_subscriptions").Where("id = ?", sub.ID).Pluck("group_on_end", &target).Error; err != nil {
				return err
			}
			if target != sub.GroupOnEnd {
				return fmt.Errorf("subscription %d end group verification failed", sub.ID)
			}
		}
	}
	for _, col := range []struct {
		table, name string
		schema      any
	}{{"users", "subscription_group", &sourceUser{}}, {"user_subscriptions", "prev_user_group", &sourceSubscription{}}} {
		if m.HasColumn(col.table, col.name) {
			if err := m.DropColumn(col.schema, col.name); err != nil {
				return err
			}
		}
	}
	return m.DropTable(&checkpoint{})
}
