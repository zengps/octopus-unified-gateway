package op

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
)

// 请求日志的落库路径: 转发终态只把一份元数据快照放进有界队列, 后台协程每 2 秒或攒够一批再整批写入。
//
// 为什么不在终态里同步写: 起写那一刻可能正持着 relay 的全局锁, 慢库会把全部转发堵在这里。
// 队列满时丢弃并计数: 日志是旁路, 丢日志远好过拖慢真实请求, 但丢弃必须可见。
const (
	requestLogQueueSize     = 4096            // 待写队列的容量; 满即丢弃并计数。
	requestLogBatchSize     = 200             // 单批写入的最大行数, 也是攒批的触发阈值。
	requestLogFlushInterval = 2 * time.Second // 低频时最多等这么久先写一批。
	requestLogWriteTimeout  = 30 * time.Second
	requestLogPruneTimeout  = 2 * time.Minute // 保留期裁剪的超时。
)

// requestLogOp 是写库队列里的一项: 一条元数据快照, 或一次清空请求(clear 非 nil)。
// 清空与写入走同一条队列, 才能严格按先后执行: 清空之前入队的行随历史一起删掉, 之后结束的请求照常落库。
// 分开走的话, 清空那一刻还在队列或待写批次里的行会在下一次攒批时被写回去。
type requestLogOp struct {
	row   model.RequestLog
	clear chan<- error // 清空请求的回执通道, 容量 1, 执行者写入结果后不阻塞。
}

var requestLogQueue = make(chan requestLogOp, requestLogQueueSize)
var requestLogDropped atomic.Uint64

// RequestLogAppend 把一条已结束请求的元数据放进待写队列。
// 纯内存操作, 从不阻塞调用方; 队列满时丢弃该行并累计计数。
func RequestLogAppend(row model.RequestLog) {
	select {
	case requestLogQueue <- requestLogOp{row: row}:
	default:
		// 只在第一次与每满 1000 条时打一行: 队列长期堵塞时不该让每条丢弃都写一次日志。
		if dropped := requestLogDropped.Add(1); dropped == 1 || dropped%1000 == 0 {
			log.Warnf("request log queue full, dropped %d rows", dropped)
		}
	}
}

var (
	requestLogWriterMu   sync.Mutex
	requestLogWriterStop chan struct{}
	requestLogWriterDone chan struct{}
)

// StartRequestLogWriter 启动后台写库协程; 重复调用安全。
// 由进程入口在数据库就绪后调用一次; 队列在包初始化时就存在, 启动前入队的行同样会被写出去。
func StartRequestLogWriter() {
	requestLogWriterMu.Lock()
	defer requestLogWriterMu.Unlock()
	if requestLogWriterStop != nil {
		return
	}
	requestLogWriterStop = make(chan struct{})
	requestLogWriterDone = make(chan struct{})
	go requestLogWriterLoop(requestLogWriterStop, requestLogWriterDone)
}

// StopRequestLogWriter 让后台把手上这一批写完再退出, 并等它收尾; 未启动时直接返回。
func StopRequestLogWriter() {
	requestLogWriterMu.Lock()
	stop, done := requestLogWriterStop, requestLogWriterDone
	requestLogWriterStop, requestLogWriterDone = nil, nil
	requestLogWriterMu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	<-done
}

// requestLogWriterLoop 攒批写库: 攒够 requestLogBatchSize 行立即写, 否则最多等一个 tick。
func requestLogWriterLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(requestLogFlushInterval)
	defer ticker.Stop()
	pending := make([]model.RequestLog, 0, requestLogBatchSize)
	flush := func() {
		if len(pending) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), requestLogWriteTimeout)
		defer cancel()
		if err := persistRequestLogs(ctx, pending); err != nil {
			log.Errorf("request log save error: %v", err)
		}
		pending = pending[:0]
	}
	for {
		select {
		case <-stop:
			flush()
			return
		case item := <-requestLogQueue:
			if item.clear != nil {
				// 清空排在这批行之后: 还没写的行属于被清空的历史, 直接丢掉, 不再写回去。
				pending = pending[:0]
				ctx, cancel := context.WithTimeout(context.Background(), requestLogWriteTimeout)
				item.clear <- clearRequestLogs(ctx)
				cancel()
				continue
			}
			pending = append(pending, item.row)
			if len(pending) >= requestLogBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

// RequestLogFlush 把队列里现有的行整批写入数据库, 供退出前补写; 队列空时立即返回。
// 写入失败的行已经离开队列, 只返回错误不再放回: 进程正在退出, 日志是旁路, 不该反过来拖住退出。
// 队列里的清空请求照常按先后执行: 排在它前面、还没写的行直接丢掉。
func RequestLogFlush(ctx context.Context) error {
	batch := make([]model.RequestLog, 0, requestLogBatchSize)
	for {
		select {
		case item := <-requestLogQueue:
			if item.clear != nil {
				batch = batch[:0]
				err := clearRequestLogs(ctx)
				item.clear <- err
				if err != nil {
					return err
				}
				continue
			}
			batch = append(batch, item.row)
			if len(batch) < requestLogBatchSize {
				continue
			}
		default:
			if len(batch) == 0 {
				return nil
			}
		}
		if err := persistRequestLogs(ctx, batch); err != nil {
			return err
		}
		batch = batch[:0]
	}
}

// persistRequestLogs 写入一批快照; 整批一次事务, 比逐行往返快得多。
func persistRequestLogs(ctx context.Context, rows []model.RequestLog) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("request log save: database is not initialized")
	}
	if err := conn.WithContext(ctx).Create(&rows).Error; err != nil {
		return fmt.Errorf("request log save: %w", err)
	}
	return nil
}

// RequestLogList 按 ID 倒序返回一页历史, beforeID 为 0 时从最新一条开始。
// 倒序走主键索引(主键即请求到达顺序), 不会退化成全表扫描。
func RequestLogList(ctx context.Context, beforeID uint64, limit int) ([]model.RequestLog, error) {
	conn := db.GetDB()
	if conn == nil {
		return nil, fmt.Errorf("request log list: database is not initialized")
	}
	query := conn.WithContext(ctx).Order("id DESC").Limit(limit)
	if beforeID > 0 {
		query = query.Where("id < ?", beforeID)
	}
	var rows []model.RequestLog
	if err := query.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("request log list: %w", err)
	}
	return rows, nil
}

// RequestLogMaxID 返回库里最大的请求 ID, 供进程启动时接上自增序号; 空表返回 0。
func RequestLogMaxID(ctx context.Context) (uint64, error) {
	conn := db.GetDB()
	if conn == nil {
		return 0, fmt.Errorf("request log max id: database is not initialized")
	}
	var row struct{ ID uint64 }
	if err := conn.WithContext(ctx).Model(&model.RequestLog{}).
		Select("COALESCE(MAX(id), 0) AS id").Scan(&row).Error; err != nil {
		return 0, fmt.Errorf("request log max id: %w", err)
	}
	return row.ID, nil
}

// RequestLogPrune 删除结束时间早于保留期的记录, 只按结束时间裁:
// 仍在进行的请求还没有结束时间, 也不在库里。
func RequestLogPrune(ctx context.Context, now time.Time) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("request log prune: database is not initialized")
	}
	cutoff := now.AddDate(0, 0, -model.RequestLogRetentionDays)
	if err := conn.WithContext(ctx).Where("finished_at < ?", cutoff).
		Delete(&model.RequestLog{}).Error; err != nil {
		return fmt.Errorf("request log prune: %w", err)
	}
	return nil
}

// RequestLogPruneTask 是定时任务入口: 每天跑一次, 启动时也跑一次以补上停机期间过期的行。
func RequestLogPruneTask() {
	ctx, cancel := context.WithTimeout(context.Background(), requestLogPruneTimeout)
	defer cancel()
	if err := RequestLogPrune(ctx, time.Now()); err != nil {
		log.Errorf("%v", err)
	}
}

// RequestLogClear 清空全部历史。
// 清空是用户的明确动作, 连库一起清: 只清内存窗口的话, 刷新页面后旧日志会从库里重新出现。
// 写库协程在跑时, 清空作为一项排进写库队列, 由协程按先后执行(见 requestLogOp);
// 协程没跑时(启动前、退出后)就在这里丢掉队列里的行再删表。
func RequestLogClear(ctx context.Context) error {
	requestLogWriterMu.Lock()
	if requestLogWriterStop == nil {
		defer requestLogWriterMu.Unlock()
		var waiting []chan<- error
	drain:
		for {
			select {
			case item := <-requestLogQueue:
				if item.clear != nil {
					waiting = append(waiting, item.clear)
				}
			default:
				break drain
			}
		}
		err := clearRequestLogs(ctx)
		for _, reply := range waiting {
			reply <- err
		}
		return err
	}
	requestLogWriterMu.Unlock()

	reply := make(chan error, 1)
	select {
	case requestLogQueue <- requestLogOp{clear: reply}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// clearRequestLogs 删除表里的全部历史行。
func clearRequestLogs(ctx context.Context) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("request log clear: database is not initialized")
	}
	if err := conn.WithContext(ctx).Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.RequestLog{}).Error; err != nil {
		return fmt.Errorf("request log clear: %w", err)
	}
	return nil
}