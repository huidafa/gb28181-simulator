package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gb28181-camera-simulator/internal/config"
)

func TestDaemonStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	statePath, err := stateFilePath(configPath)
	if err != nil {
		t.Fatalf("stateFilePath() 错误: %v", err)
	}
	if filepath.Dir(statePath) != dir {
		t.Fatalf("状态文件应位于配置文件同目录: %s", statePath)
	}

	cfg := config.DefaultConfig()
	cfg.Server.BindAddr = "0.0.0.0"
	cfg.Server.WebPort = 8099
	if err := writeDaemonState(statePath, configPath, cfg, "background", 12345); err != nil {
		t.Fatalf("writeDaemonState() 错误: %v", err)
	}

	st, err := readDaemonState(statePath)
	if err != nil {
		t.Fatalf("readDaemonState() 错误: %v", err)
	}
	if st.PID != 12345 || st.Mode != "background" || st.WebPort != 8099 {
		t.Fatalf("状态内容错误: %+v", st)
	}
	if got := webBaseURL(st); got != "http://127.0.0.1:8099" {
		t.Fatalf("webBaseURL() = %s", got)
	}

	// 非所属 PID 不得删除状态文件；所属 PID 才清理
	removeDaemonStateIfOwned(statePath, 999)
	if _, err := os.Stat(statePath); err != nil {
		t.Fatal("非所属 PID 不应删除状态文件")
	}
	removeDaemonStateIfOwned(statePath, 12345)
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatal("所属 PID 应删除状态文件")
	}
}

func TestWithDaemonEnv(t *testing.T) {
	env := withDaemonEnv([]string{"PATH=/bin", daemonModeEnv + "=old"})
	found := 0
	for _, item := range env {
		if strings.HasPrefix(item, daemonModeEnv+"=") {
			found++
			if item != daemonModeEnv+"=1" {
				t.Fatalf("后台模式环境变量应被覆盖为 1: %s", item)
			}
		}
	}
	if found != 1 {
		t.Fatalf("后台模式环境变量应只保留一份，实际: %d", found)
	}
}

func TestWithEnvValue(t *testing.T) {
	env := withEnvValue([]string{"PATH=/bin", daemonLogFileEnv + "=/old/path.log"}, daemonLogFileEnv, "/new/path.log")
	found := 0
	for _, item := range env {
		if strings.HasPrefix(item, daemonLogFileEnv+"=") {
			found++
			if item != daemonLogFileEnv+"=/new/path.log" {
				t.Fatalf("环境变量应被覆盖为新值: %s", item)
			}
		}
	}
	if found != 1 {
		t.Fatalf("日志文件环境变量应只保留一份，实际: %d", found)
	}
}

func TestSetupRunLoggerUsesRotatingFile(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "gb28181-simulator.log")
	t.Setenv(daemonLogFileEnv, logPath)

	cfg := config.DefaultConfig()
	cfg.Server.LogMaxSizeMB = 1
	cfg.Server.LogMaxAgeDays = 7
	logger, cleanup := setupRunLogger(cfg)
	defer cleanup()

	line := strings.Repeat("x", 1024)
	for i := 0; i < 1100; i++ {
		logger.Println(line)
	}

	archives, err := filepath.Glob(filepath.Join(dir, "logs", "gb28181-simulator-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(archives) == 0 {
		t.Fatalf("日志超过大小上限后应生成轮转归档文件")
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("读取活动日志失败: %v", err)
	}
	if info.Size() >= 1024*1024 {
		t.Fatalf("活动日志应被截断到上限以内: size=%d", info.Size())
	}
}
