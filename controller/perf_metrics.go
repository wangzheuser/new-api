package controller

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

func visiblePerfMetricGroups(c *gin.Context) ([]string, error) {
	usable, err := service.GetUserEffectiveGroups(c.GetInt("id"), common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	if err != nil {
		return nil, err
	}
	groups := make([]string, 0, len(usable))
	for group := range usable {
		if group == "auto" || ratio_setting.ContainsGroupRatio(group) {
			groups = append(groups, group)
		}
	}
	return groups, nil
}

func GetPerfMetricsSummary(c *gin.Context) {
	activeGroups, err := visiblePerfMetricGroups(c)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	getPerfMetricsSummary(c, activeGroups)
}

func GetDashboardPerfMetricsSummary(c *gin.Context) {
	groups := []string{"auto"}
	for group := range ratio_setting.GetGroupRatioCopy() {
		if group != "auto" {
			groups = append(groups, group)
		}
	}
	getPerfMetricsSummary(c, groups)
}

func getPerfMetricsSummary(c *gin.Context, activeGroups []string) {
	hours := 24
	if rawHours := c.Query("hours"); rawHours != "" {
		if parsed, err := strconv.Atoi(rawHours); err == nil {
			hours = parsed
		}
	}

	if group := c.Query("group"); group != "" {
		if !slices.Contains(activeGroups, group) {
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"message": "group is invalid",
			})
			return
		}
		activeGroups = []string{group}
	}

	result, err := perfmetrics.QuerySummaryAll(hours, activeGroups)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    result,
	})
}

func GetPerfMetrics(c *gin.Context) {
	modelName := c.Query("model")
	if modelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "model is required",
		})
		return
	}

	hours := 24
	if rawHours := c.Query("hours"); rawHours != "" {
		if parsed, err := strconv.Atoi(rawHours); err == nil {
			hours = parsed
		}
	}

	groups, err := visiblePerfMetricGroups(c)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	result, err := perfmetrics.Query(perfmetrics.QueryParams{
		Model:         modelName,
		Group:         c.Query("group"),
		Hours:         hours,
		AllowedGroups: groups,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    result,
	})
}
