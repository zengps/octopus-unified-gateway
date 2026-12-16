package handlers

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveHelperPath 是缺陷 1 的验收面: 配置里写相对名字时, 助手路径必须按可执行文件目录定成绝对路径。
// 之前它原样交给 exec.Command, os/exec 找到相对于当前目录的同名文件会以 exec.ErrDot 拒绝执行,
// 于是每一次 codex 交换都失败。
func TestResolveHelperPath(t *testing.T) {
	base := t.TempDir()
	helper := filepath.Join(base, codexHelperName)
	if err := os.WriteFile(helper, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		given string
		want string
	}{
		{"relative name", codexHelperName, helper},
		{"relative path", "./" + codexHelperName, helper},
		{"absolute path", helper, helper},
		{"empty uses the default next to the executable", "", helper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveHelperPath(tc.given, base)
			if err != nil {
				t.Fatalf("resolveHelperPath(%q) = %v", tc.given, err)
			}
			if got != tc.want {
				t.Fatalf("resolveHelperPath(%q) = %q, want %q", tc.given, got, tc.want)
			}
			if !filepath.IsAbs(got) {
				t.Fatalf("resolved helper %q is not absolute", got)
			}
			// 绝对路径不会走 LookPath 的相对目录分支, 因此不会出现 ErrDot。
			if cmd := exec.Command(got); cmd.Err != nil {
				t.Fatalf("exec.Command(%q) rejected the resolved path: %v", got, cmd.Err)
			}
		})
	}
}

// TestResolveHelperPathMissing 助手不在时要在启动阶段报清楚: 说出配置项、实际找的位置与缺文件这件事。
func TestResolveHelperPathMissing(t *testing.T) {
	base := t.TempDir()
	_, err := resolveHelperPath("codex_xport.exe", base)
	if err == nil {
		t.Fatal("a missing helper was accepted")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error %v does not wrap fs.ErrNotExist", err)
	}
	for _, want := range []string{"egress.codex_helper", filepath.Join(base, "codex_xport.exe")} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}

	// 留空不要求文件存在: 不用 Codex 的部署不带助手, 启动不该因此失败。
	if got, err := resolveHelperPath("", base); err != nil || got != filepath.Join(base, codexHelperName) {
		t.Fatalf("empty helper = %q, %v; want the default path without an existence check", got, err)
	}

	directory := filepath.Join(base, "helpers")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveHelperPath("helpers", base); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("a directory was accepted as the helper: %v", err)
	}
}

// TestResolveHelperPathDoesNotUseWorkingDirectory 相对写法只按可执行文件目录解析:
// 当前目录里放一个同名文件也不能被取用, 否则配置的解析结果随启动目录漂移。
func TestResolveHelperPathDoesNotUseWorkingDirectory(t *testing.T) {
	exeDir := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, codexHelperName), []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	got, err := resolveHelperPath(codexHelperName, exeDir)
	if err == nil {
		t.Fatalf("resolved %q from the working directory", got)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error %v does not wrap fs.ErrNotExist", err)
	}
}