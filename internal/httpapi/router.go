package httpapi

// Gin 传输层(改进计划任务10):复用 PlatformService,保持与 stdlib 仪表盘
// 完全一致的 URL 合同;标准库 http.Server 继续负责超时与优雅关闭。
// 认证:配置了 token 时所有 /api 请求必须携带 Authorization: Bearer <token>。

import (
	"net/http"
	"strings"

	"akira-reference/internal/app"

	"github.com/gin-gonic/gin"
)

// New 构建 Gin 引擎;token 为空表示不做认证(仅限回环监听场景)。
func New(svc *app.PlatformService, token string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.GET("/", func(c *gin.Context) {
		c.Data(200, "text/html; charset=utf-8", []byte(app.DashboardHTML()))
	})

	auth := func(c *gin.Context) {
		if token == "" {
			c.Next()
			return
		}
		h := c.GetHeader("Authorization")
		if h == "Bearer "+token {
			c.Next()
			return
		}
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
	}
	limit := int64(64 << 10)
	api := r.Group("/api", auth)
	{
		api.GET("/incidents", func(c *gin.Context) {
			counts, err := svc.IncidentCounts()
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			recent, err := svc.IncidentListFiltered(limitParam(c, 50, 500),
				c.Query("status"), c.Query("severity"), c.Query("rule_id"))
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, gin.H{"counts": counts, "incidents": recent})
		})
		api.GET("/incident/:id", func(c *gin.Context) {
			detail, err := svc.Incident(c.Param("id"))
			if err != nil {
				c.JSON(404, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, detail)
		})
		api.GET("/jobs", func(c *gin.Context) {
			jobs, err := svc.JobList(limitParam(c, 50, 500))
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, gin.H{"jobs": app.PublicJobs(jobs)})
		})
		api.GET("/notifications", func(c *gin.Context) {
			notices, err := svc.NotificationList(limitParam(c, 50, 500))
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, gin.H{"notifications": app.PublicNotifications(notices)})
		})
		api.GET("/export", func(c *gin.Context) {
			list, err := svc.IncidentListFiltered(limitParam(c, 100, 1000),
				c.Query("status"), c.Query("severity"), c.Query("rule_id"))
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			c.Header("Content-Disposition", `attachment; filename="akira-incidents.json"`)
			c.JSON(200, gin.H{"incidents": list})
		})
		api.GET("/approvals", func(c *gin.Context) {
			approvals, err := svc.ApprovalList(c.Query("incident_id"), limitParam(c, 50, 500))
			if err != nil {
				c.JSON(500, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, gin.H{"approvals": app.PublicApprovals(approvals)})
		})
		api.POST("/approve", func(c *gin.Context) {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
			var req struct {
				IncidentID  string `json:"incident_id"`
				ActionIndex int64  `json:"action_index"`
				Approver    string `json:"approver"`
				Note        string `json:"note"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				c.JSON(400, gin.H{"error": "invalid JSON body: " + err.Error()})
				return
			}
			action, err := svc.Approve(req.IncidentID, req.ActionIndex, req.Approver, req.Note)
			if err != nil {
				code := 500
				msg := err.Error()
				switch {
				case strings.Contains(msg, "required") || strings.Contains(msg, "out of range"):
					code = 400
				case strings.Contains(msg, "already approved") || strings.Contains(msg, "no report"):
					code = 409
				}
				c.JSON(code, gin.H{"error": msg})
				return
			}
			c.JSON(200, gin.H{"status": "granted", "incident_id": req.IncidentID,
				"action_index": req.ActionIndex, "action": action})
		})
	}
	return r
}

func limitParam(c *gin.Context, def, max int) int {
	n := c.Query("limit")
	v := 0
	for _, ch := range n {
		if ch < '0' || ch > '9' {
			v = 0
			break
		}
		v = v*10 + int(ch-'0')
	}
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}
