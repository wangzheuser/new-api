package controller

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateStandardChannelBalanceRoutesSub2API(t *testing.T) {
	old := model.DB
	db, _ := openTaskDialectDatabase(t, &model.Channel{})
	model.DB = db
	oldCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { model.DB = old; common.MemoryCacheEnabled = oldCache })
	router := gin.New()
	router.GET("/api/channel/update_balance/:id", UpdateChannelBalance)

	for _, tc := range []struct {
		name, reply string
		want        float64
		wantError   bool
	}{
		{"remaining preferred", `{"balance":100,"remaining":986.17194888,"isValid":true}`, 986.17194888, false},
		{"wallet fallback", `{"balance":42.5,"isValid":true}`, 42.5, false},
		{"zero balance", `{"remaining":0,"balance":100}`, 0, false},
		{"negative wallet", `{"balance":-1,"remaining":-1,"mode":"unrestricted"}`, -1, false},
		{"limited subscription", `{"remaining":4,"subscription":{"weekly_limit_usd":10}}`, 4, false},
		{"missing values", `{"remaining":null,"balance":null}`, 0, true},
		{"invalid key", `{"isValid":false,"remaining":10}`, 0, true},
		{"unlimited subscription", `{"remaining":-1,"subscription":{"daily_limit_usd":null,"monthly_limit_usd":null}}`, 0, true},
		{"invalid JSON", `{`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/usage", r.URL.Path)
				assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer server.Close()
			channel := &model.Channel{Type: constant.ChannelTypeSub2API, Name: tc.name, BaseURL: &server.URL, Key: "test-key", Balance: 12.5}
			require.NoError(t, db.Create(channel).Error)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/channel/update_balance/"+strconv.Itoa(channel.Id), nil))
			require.Equal(t, http.StatusOK, rec.Code)
			var result struct {
				Success    bool
				Balance    *float64
				MessageKey string `json:"message_key"`
			}
			require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &result))
			require.Equal(t, !tc.wantError, result.Success)
			expected := tc.want
			if tc.wantError {
				require.Nil(t, result.Balance)
				if tc.name != "invalid JSON" {
					assert.NotEmpty(t, result.MessageKey)
				}
				expected = 12.5
			} else {
				require.NotNil(t, result.Balance)
				assert.InDelta(t, tc.want, *result.Balance, 1e-8)
			}
			var stored model.Channel
			require.NoError(t, db.First(&stored, channel.Id).Error)
			assert.InDelta(t, expected, stored.Balance, 1e-8)
		})
	}
	empty := ""
	_, err := updateChannelSub2APIBalance(&model.Channel{BaseURL: &empty})
	require.Error(t, err)
}
