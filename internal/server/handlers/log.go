package handlers

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/log").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/overview/stream", http.MethodGet).
				Handle(streamOverview),
		).
		AddRoute(
			router.NewRoute("/request-body/:id", http.MethodGet).
				Handle(getRequestBody),
		).
		AddRoute(
			router.NewRoute("/response-body/:id", http.MethodGet).
				Handle(getResponseBody),
		).
		// 保留旧正文地址; 静态前缀与 :id 分支可在 Gin 中共存。
		AddRoute(
			router.NewRoute("/:id/request-body", http.MethodGet).
				Handle(getRequestBody),
		).
		AddRoute(
			router.NewRoute("/:id/response-body", http.MethodGet).
				Handle(getResponseBody),
		).
		AddRoute(
			router.NewRoute("/stop/:id", http.MethodPost).
				Handle(stopRequest),
		).
		AddRoute(
			router.NewRoute("/stop/:id/:round", http.MethodPost).
				Handle(stopRequest),
		).
		AddRoute(
			router.NewRoute("/:id/:round/stop", http.MethodPost).
				Handle(stopRequest),
		).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listLogs),
		).
		AddRoute(
			router.NewRoute("/clear", http.MethodDelete).
				Handle(clearLog),
		)
}

// stopRequest 按是否提供轮次参数, 中止单个轮次或整个请求。
func stopRequest(c *gin.Context) {
	requestID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	if roundText := c.Param("round"); roundText != "" {
		round, err := strconv.Atoi(roundText)
		if err != nil || round < 1 {
			resp.Error(c, http.StatusBadRequest, "invalid round")
			return
		}
		relay.Interrupt(requestID, round)
	} else {
		relay.CancelRequest(requestID)
	}
	c.Status(http.StatusNoContent)
}

// clearLog 清空内存里的日志窗口、正文与库里的历史, 并在释放记录引用后主动执行垃圾回收。
func clearLog(c *gin.Context) {
	// 先清库再清内存: 库清了而内存没清还能重试, 反过来会让旧日志在刷新页面后重新出现。
	if err := op.RequestLogClear(c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	relay.Clear()
	runtime.GC()
	c.Status(http.StatusNoContent)
}

// getRequestBody 返回指定请求的原始请求体; 正文已过期或已清理时 data 为 null。
func getRequestBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, bodyOrNull(id, relay.RequestBody))
}

// getResponseBody 返回指定请求当前保存的响应体; 正文已过期或已清理时 data 为 null。
func getResponseBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, bodyOrNull(id, relay.ResponseBody))
}

// bodyOrNull 把"正文还在内存里"翻译成响应体: 还在就给正文本身(可能是空串),
// 已过期或被容量挤出则给 nil 指针, 让 JSON 输出 data: null —— 界面据此显示"已过期"而不是"无内容"。
func bodyOrNull(id uint64, load func(uint64) (string, bool)) *string {
	body, ok := load(id)
	if !ok {
		return nil
	}
	return &body
}

// logListResponse 是历史分页的一页: 解析好的元数据快照, 界面拿到就能直接当卡片渲染。
//
// 页里直接给 RequestState 而不是再包一层 {id, payload}: 历史卡片与实时卡片共用同一份形状,
// 前端合并两路数据时不必为来源不同各写一套解析。
type logListResponse struct {
	Items   []json.RawMessage `json:"items"`    // 按 ID 倒序的元数据快照, 每条就是一个 RequestState。
	HasMore bool              `json:"has_more"` // 后面是否还有更早的记录; false 表示已翻到最早的保留期边界。
}

const (
	logListDefaultLimit = 50  // 不指定 limit 时一页的条数。
	logListMaxLimit     = 200 // 单页上限: 再大就接近"把整张表搬给前端", 分页失去意义。
)

// listLogs 按 ID 倒序返回一页库里的历史元数据。
// 查询只碰库, 不读内存窗口: 内存窗口只保最近的几十条, 而历史可能横跨两个月, 两者混在一起读会把整表拖进服务进程。
func listLogs(c *gin.Context) {
	var beforeID uint64
	if text := c.Query("before"); text != "" {
		id, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, "invalid before id")
			return
		}
		beforeID = id
	}
	limit := logListDefaultLimit
	if text := c.Query("limit"); text != "" {
		value, err := strconv.Atoi(text)
		if err != nil || value < 1 {
			resp.Error(c, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = min(value, logListMaxLimit)
	}

	// 多取一条只用来判断"还有没有下一页", 不必再跑一次计数查询。
	rows, err := op.RequestLogList(c.Request.Context(), beforeID, limit+1)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		// 快照是写入时整份序列化的, 这里原样透传: 重新解码再编码只会丢掉当时的样子。
		items = append(items, json.RawMessage(row.Payload))
	}
	resp.Success(c, logListResponse{Items: items, HasMore: hasMore})
}

// streamOverview 逐条发送建立连接时的概览及后续请求更新。
func streamOverview(c *gin.Context) {
	prepareSSE(c)
	snapshot, updates := relay.OpenRequestStream()
	defer relay.CloseRequestStream(updates)
	if len(snapshot) == 0 {
		// Flush a real SSE comment so proxies forward the empty-state response immediately.
		if _, err := c.Writer.Write([]byte(": connected\n\n")); err != nil {
			return
		}
		c.Writer.Flush()
	}
	for _, request := range snapshot {
		if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
			return
		}
		c.Writer.Flush()
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := c.Writer.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			c.Writer.Flush()
		case request, ok := <-updates:
			if !ok {
				return
			}
			if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
				return
			}
			c.Writer.Flush()
		}
	}
}

// prepareSSE 设置实时日志连接需要的响应头。
func prepareSSE(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
}
