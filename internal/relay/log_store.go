package relay

import (
	"context"
	"encoding/json"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/charmbracelet/log"
)

// 本文件是请求日志的存储: 进程内元数据窗口的常量、正文仓库, 以及元数据交给后台写库队列的出口。
//
// 正文与元数据分开保存, 因为两者该留多久完全不同: 元数据(什么时候、哪个模型、多快、多少 Token)
// 结束后进入最近窗口并落库保留 62 天, 供日志页往回翻; 正文只回答"刚才这条请求发了什么、回了什么",
// 结束后保留 30 分钟, 全部正文共占的内存超过上限时从最早结束的开始挤出。
// 仍在进行的请求没有结束时刻, 既不过期也不被挤出 —— 它的正文还在被转发链路使用。
//
// 这里不引入定时清理: 每次读写正文都会顺带检查队首, 过期与超限的正文在下一次访问时释放;
// 闲置时的占用上限由 bodyTotalLimit 兜住, 另有一个低频任务调用 PruneBodies 及时归还内存。
const (
	maxRetryErrors        = 20                      // 单个请求保留的失败轮次上限, 防止长重试把每次推送的快照撑大。
	streamBuffer          = 16                      // 单个状态流连接的非阻塞消息缓冲容量。
	maxFinished           = 50                      // 进程内保留的已结束请求数量, 状态流重连后补发的窗口。
	outputPublishInterval = 500 * time.Millisecond  // 输出字符数实时推送的最短发布间隔。
	bodyRetention         = 30 * time.Minute        // 请求结束后正文仍可查看的时长; 卡片上标明同一口径。
)

// nowFunc 取当前时间; 测试替换它以直接跨过保留期, 不必真的等待 30 分钟。
var nowFunc = time.Now

// bodyTotalLimit 是全部正文的内存上限(64 MiB), 超出时按结束时间从最旧的开始挤出。
// 写成变量只为测试能用几十字节验证挤出顺序, 不必真的分配 64 MiB。
var bodyTotalLimit = 64 << 20

// bodyEntry 是一条请求的正文; finished 为零值表示请求仍在进行。
type bodyEntry struct {
	request  string
	response string
	finished time.Time
}

// 正文仓库的全部状态, 由 state.go 的 mu 保护。
var (
	bodies    = make(map[uint64]*bodyEntry) // 按请求 ID 保存的正文。
	bodyOrder = make([]uint64, 0, 128)      // 已结束请求按结束顺序排列的 ID; 队首最早过期, 也最早被挤出。
	bodyBytes int                           // 全部正文的字节数。
)

func (b *bodyEntry) size() int {
	return len(b.request) + len(b.response)
}

// registerBodyLocked 在请求到达时保存请求体; 调用方必须持有 mu。
func registerBodyLocked(id uint64, body string) {
	bodies[id] = &bodyEntry{request: body}
	bodyBytes += len(body)
	pruneBodiesLocked(nowFunc())
}

// setResponseBodyLocked 覆盖保存响应体; 调用方必须持有 mu。
func setResponseBodyLocked(id uint64, body string) {
	entry := bodies[id]
	if entry == nil {
		// 请求体为空时也总有一条记录: 有记录才表示正文没有过期, 空串仍然可以正常展示。
		entry = &bodyEntry{}
		bodies[id] = entry
	}
	bodyBytes += len(body) - len(entry.response)
	entry.response = body
	pruneBodiesLocked(nowFunc())
}

// finishBodyLocked 记下结束时刻, 正文从此进入过期与挤出队列; 调用方必须持有 mu。
func finishBodyLocked(id uint64, at time.Time) {
	entry := bodies[id]
	if entry == nil || !entry.finished.IsZero() {
		return
	}
	entry.finished = at
	bodyOrder = append(bodyOrder, id)
	pruneBodiesLocked(at)
}

// pruneBodiesLocked 释放过期与超限的正文; 调用方必须持有 mu。
//
// bodyOrder 按结束时间排列, 队首就是最早结束的正文: 它要么已经过了 30 分钟, 要么最该先被挤出。
// 队首还有效时后面的只会更晚结束, 因此可以直接停下。
func pruneBodiesLocked(now time.Time) {
	for len(bodyOrder) > 0 {
		id := bodyOrder[0]
		entry := bodies[id]
		if entry == nil { // 已被别的路径释放, 丢掉占位即可。
			bodyOrder = bodyOrder[1:]
			continue
		}
		if now.Sub(entry.finished) < bodyRetention && bodyBytes <= bodyTotalLimit {
			return
		}
		bodyBytes -= entry.size()
		delete(bodies, id)
		bodyOrder = bodyOrder[1:]
	}
}

// clearBodiesLocked 释放全部已结束请求的正文; 仍在进行的请求连正文一起保留。
// 调用方必须持有 mu。
func clearBodiesLocked() {
	for _, id := range bodyOrder {
		entry := bodies[id]
		if entry == nil {
			continue
		}
		bodyBytes -= entry.size()
		delete(bodies, id)
	}
	bodyOrder = bodyOrder[:0]
}

// RequestBody 返回指定请求保存的原始请求体; 正文已过期、已被容量挤出或已清空时 ok 为 false。
func RequestBody(id uint64) (string, bool) {
	mu.Lock()
	defer mu.Unlock()

	pruneBodiesLocked(nowFunc())
	entry := bodies[id]
	if entry == nil {
		return "", false
	}
	return entry.request, true
}

// ResponseBody 返回指定请求保存的响应体; 请求尚未产生响应体时为空串, 正文过期后 ok 为 false。
func ResponseBody(id uint64) (string, bool) {
	mu.Lock()
	defer mu.Unlock()

	pruneBodiesLocked(nowFunc())
	entry := bodies[id]
	if entry == nil {
		return "", false
	}
	return entry.response, true
}

// PruneBodies 释放过期正文占用的内存; 由定时任务调用, 空闲时几乎不做事。
func PruneBodies() {
	mu.Lock()
	defer mu.Unlock()

	pruneBodiesLocked(nowFunc())
}

// persistFinishedLocked 把除正文外的元数据交给后台写库队列; 调用方必须持有 mu。
//
// 序列化留在锁内: 锁外重读的记录可能正被后续写入改写, 一份自相矛盾的快照会原样落进历史。
// 编码的是 RequestState 的公开字段, 正文是未导出字段, 因此不会进入 JSON, 也不会进库。
// 入队只是往有界通道里放一份快照, 队列满时由 op 丢弃并计数 —— 转发链路从不等待数据库。
func persistFinishedLocked(r *RequestState) {
	payload, err := json.Marshal(r)
	if err != nil {
		log.Warnf("failed to encode request log %d: %v", r.ID, err)
		return
	}
	op.RequestLogAppend(model.RequestLog{
		ID:         r.ID,
		StartedAt:  r.StartedAt,
		FinishedAt: r.StartedAt.Add(r.Duration),
		Payload:    string(payload),
	})
}

// InitRequestIDs 把进程内请求 ID 接到库里已有的最大 ID 之后。
//
// 重启后 idSeq 从零重新开始, 不接上就会与历史行撞号: 日志页按 ID 去重合并实时与历史,
// 撞号会让新请求被当成旧日志、或者让旧日志被新记录覆盖。必须在服务开始接收请求之前调用。
func InitRequestIDs() error {
	maxID, err := op.RequestLogMaxID(context.Background())
	if err != nil {
		return err
	}
	for {
		current := idSeq.Load()
		if current >= maxID {
			return nil
		}
		if idSeq.CompareAndSwap(current, maxID) {
			return nil
		}
	}
}