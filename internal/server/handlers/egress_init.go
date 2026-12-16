package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/ingress/omp"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

// egressStateDir is the directory the transports keep their identity anchors
// in. The status page reads the seed and Codex state from it without writing.
var egressStateDir string

// Assigned once, before the HTTP listener opens. No runtime writer participates.
var ompCompatibility gin.HandlerFunc

func InitEgress(stateDir, helper string) error {
	if stateDir == "" {
		return fmt.Errorf("egress.state_dir is empty")
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return err
	}
	catalog, err := profiles.Load(stateDir)
	if err != nil {
		return fmt.Errorf("load egress profiles: %w", err)
	}
	salt, err := omp.LoadSalt(filepath.Join(stateDir, "omp-device-salt"))
	if err != nil {
		return fmt.Errorf("load omp device salt: %w", err)
	}
	helper, err = resolveCodexHelper(helper)
	if err != nil {
		return err
	}
	egressStateDir = stateDir
	// Measure the Go default ClientHello and the SChannel helper's hello once.
	// Both are loopback captures against 127.0.0.1; a failure only leaves the
	// page with the profile template.
	plainstats.Measure(helper)
	profiles.SetCurrent(catalog)
	registry.SetCurrent(registry.New(registry.PersonaFactory(stateDir, helper)))
	ompCompatibility = omp.Middleware(omp.Options{Salt: salt, AnyKeys: enabledAnyKeys})
	return nil
}

// codexHelperName 是网关可执行文件旁边那个 codex 助手的默认文件名。
const codexHelperName = "codex_xport.exe"

// resolveCodexHelper 把 egress.codex_helper 定成可执行文件旁边的绝对路径并确认文件存在。
// 相对写法按可执行文件所在目录解析, 而不是当前工作目录: os/exec 找到相对于当前目录的同名文件会以
// exec.ErrDot 拒绝执行(按 PATH 语义那等于可以被劫持), 于是配置里写 "codex_xport.exe" 会让每一次
// codex 交换都失败。这里在启动时定一次, 定不到就把原因说清楚, 而不是等第一个请求才发现助手不在。
func resolveCodexHelper(helper string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("egress.codex_helper: locate the gateway executable: %w", err)
	}
	return resolveHelperPath(helper, filepath.Dir(executable))
}

// resolveHelperPath 按 base 解析 helper; 单独拆出来是为了让测试传一个目录, 而不必依赖测试二进制自身的位置。
// 留空时取默认位置且不要求文件存在: 不用 Codex 伪装的部署(包括非 Windows)本就不带这个助手,
// 启动不该因一个用不上的文件失败; 真用到时 codex 传输报 start helper, 这类错误也不会被重试。
// 显式配置了就必须存在: 那是运维明确要用的文件, 找不到应当在启动时就说出来。
func resolveHelperPath(helper, base string) (string, error) {
	if helper == "" {
		return filepath.Join(base, codexHelperName), nil
	}
	resolved := helper
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(base, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("egress.codex_helper %q: %s is not usable: %w", helper, resolved, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("egress.codex_helper %q: %s is a directory", helper, resolved)
	}
	return resolved, nil
}

func enabledAnyKeys() []string {
	unique := make(map[string]struct{})
	for _, channel := range op.ChannelList() {
		if !channel.Enabled || !strings.Contains(strings.ToLower(channel.BaseURL), "anyrouter") {
			continue
		}
		for _, key := range channel.Keys {
			if key.Enabled && key.Key != "" {
				unique[key.Key] = struct{}{}
			}
		}
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func applyOMPCompatibility(c *gin.Context) {
	if ompCompatibility == nil {
		if c.GetString("client_profile") == "omp" {
			c.AbortWithStatusJSON(503, gin.H{"error": gin.H{"type": "configuration_error", "message": "omp compatibility is not initialized"}})
			return
		}
		c.Next()
		return
	}
	ompCompatibility(c)
}

func CloseEgress() {
	registry.SetCurrent(nil)
}
