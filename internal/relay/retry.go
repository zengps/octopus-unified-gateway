package relay

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"time"
)

// retryDelay 把配置的重试间隔摊开成 [base, 1.5×base) 的等待。
// 固定节拍的重试在站方看来就是一台机器: 请求体与身份相同, 两次之间的间隔还分毫不差。
// 抖动只往上加、不缩短, 配置值仍是两次尝试之间的下限, 退避的语义不变。
func retryDelay(base int) time.Duration {
	if base <= 0 {
		return 0
	}
	interval := time.Duration(base) * time.Second
	return interval + time.Duration(rand.Int64N(int64(interval)/2+1))
}

// localSetupError 标记"还没碰到上游就失败"的本地装配错误:
// 出站转换器建不出来, 渠道专用代理地址不合法, 出口注册表里没有这一代。
// 这类失败对同一份配置每次都会一模一样地发生, 换一轮重试只是把同一句报错再说一遍。
type localSetupError struct {
	err error
}

func (e *localSetupError) Error() string { return e.err.Error() }

func (e *localSetupError) Unwrap() error { return e.err }

// markLocalSetup 把本地装配错误标记成不可重试, 已是该类型时原样返回。
func markLocalSetup(err error) error {
	if err == nil {
		return nil
	}
	var setup *localSetupError
	if errors.As(err, &setup) {
		return err
	}
	return &localSetupError{err: err}
}

// permanentUpstreamError 判断一轮失败是否属于"重发也不会变好"的错误:
// 助手进程起不来(文件不在、exec.ErrDot 拒绝执行、没有权限), TLS 握手被拒或证书不被认可,
// 以及上面那类本地装配错误。
//
// 连接被拒、被重置、读超时不在其列: 那可能是对方一时的问题, 换一轮仍可能成功 ——
// 那类重复由每个入站请求的发送预算兜住(见 Forward 里的 attempts), 而不是在这里一刀切。
func permanentUpstreamError(err error) bool {
	if err == nil {
		return false
	}
	var setup *localSetupError
	if errors.As(err, &setup) {
		return true
	}
	// 可执行文件找不到、相对路径被拒、没有执行权限: 这三样都不会因为再发一次请求而改变。
	if errors.Is(err, exec.ErrDot) || errors.Is(err, exec.ErrNotFound) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	// 对方在握手阶段就拒绝(alert), 或我们发出去的 hello 根本不是 TLS(RecordHeaderError)。
	// 前者是 ClientHello 与站方不匹配, 后者是 profile 装错了, 两者都只会重复同一个结果。
	var alert tls.AlertError
	if errors.As(err, &alert) {
		return true
	}
	var record tls.RecordHeaderError
	if errors.As(err, &record) {
		return true
	}
	var opError *net.OpError
	if errors.As(err, &opError) && opError.Op == "remote error" {
		// crypto/tls 与 utls 都把收到的 alert 包成 Op="remote error" 的 net.OpError。
		return true
	}
	// 证书不被认可: 上游换了证书或域名不匹配, 重试一百次也是同一个结论。
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return true
	}
	var hostname x509.HostnameError
	if errors.As(err, &hostname) {
		return true
	}
	var invalidCertificate x509.CertificateInvalidError
	if errors.As(err, &invalidCertificate) {
		return true
	}
	return false
}