package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gb28181-camera-simulator/internal/config"
)

const (
	daemonStateFileName = ".gb28181-simulator.state"
	daemonLogFileName   = "gb28181-simulator.log"
)

// daemonState 运行状态文件内容，供 status/stop/restart 定位进程与控制接口
type daemonState struct {
	PID       int       `json:"pid"`
	Mode      string    `json:"mode"` // foreground / background
	Config    string    `json:"config"`
	BindAddr  string    `json:"bind_addr"`
	WebPort   int       `json:"web_port"`
	StartedAt time.Time `json:"started_at"`
}

func stateFilePath(configPath string) (string, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(abs), daemonStateFileName), nil
}

func readDaemonState(path string) (*daemonState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st daemonState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("解析状态文件失败: %v", err)
	}
	if st.PID <= 0 {
		return nil, fmt.Errorf("状态文件无效")
	}
	return &st, nil
}

func writeDaemonState(path, absConfig string, cfg *config.Config, mode string, pid int) error {
	st := daemonState{
		PID:       pid,
		Mode:      mode,
		Config:    absConfig,
		BindAddr:  cfg.Server.BindAddr,
		WebPort:   cfg.Server.WebPort,
		StartedAt: time.Now(),
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func removeDaemonStateIfOwned(path string, pid int) {
	st, err := readDaemonState(path)
	if err != nil {
		os.Remove(path)
		return
	}
	if st.PID == pid {
		os.Remove(path)
	}
}

// currentRunningState 读取状态文件并检查进程是否存活；过期/损坏的状态文件会被清理
func currentRunningState(statePath string) (bool, *daemonState, error) {
	st, err := readDaemonState(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil, nil
		}
		os.Remove(statePath)
		return false, nil, nil
	}
	if processAlive(st.PID) {
		return true, st, nil
	}
	os.Remove(statePath)
	return false, nil, nil
}

func webBaseURL(st *daemonState) string {
	host := strings.TrimSpace(st.BindAddr)
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("http://%s:%d", host, st.WebPort)
}

func webBaseURLFromConfig(cfg *config.Config) string {
	return webBaseURL(&daemonState{BindAddr: cfg.Server.BindAddr, WebPort: cfg.Server.WebPort})
}

func httpHealthCheck(baseURL string, timeout time.Duration) error {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(strings.TrimRight(baseURL, "/") + "/api/device/status")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	return nil
}

func requestStop(st *daemonState) error {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(webBaseURL(st), "/")+"/api/admin/stop", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("停止请求返回 HTTP %s", resp.Status)
	}
	return nil
}

func waitForExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !processAlive(pid)
}

// stopRunning 停止当前实例：优先通过本机控制接口优雅停止，失败时回退为终止进程
func stopRunning(configPath string) (bool, error) {
	statePath, err := stateFilePath(configPath)
	if err != nil {
		return false, err
	}
	st, err := readDaemonState(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		os.Remove(statePath)
		return false, nil
	}
	if !processAlive(st.PID) {
		os.Remove(statePath)
		return false, nil
	}

	if err := requestStop(st); err != nil {
		fmt.Printf("通过控制接口停止失败（%v），尝试终止进程 PID=%d...\n", err, st.PID)
		if termErr := terminateProcess(st.PID); termErr != nil {
			return true, fmt.Errorf("停止进程失败: %v", termErr)
		}
		removeDaemonStateIfOwned(statePath, st.PID)
		return true, nil
	}

	if !waitForExit(st.PID, 15*time.Second) {
		fmt.Printf("等待进程退出超时，强制终止 PID=%d...\n", st.PID)
		if err := terminateProcess(st.PID); err != nil {
			return true, fmt.Errorf("强制停止进程失败: %v", err)
		}
	}
	removeDaemonStateIfOwned(statePath, st.PID)
	return true, nil
}

func stopCommand(configPath string) error {
	wasRunning, err := stopRunning(configPath)
	if err != nil {
		return err
	}
	if !wasRunning {
		fmt.Println("模拟器未在运行")
		return nil
	}
	fmt.Println("模拟器已停止")
	return nil
}

func restartCommand(configPath string, foreground bool) error {
	if _, err := stopRunning(configPath); err != nil {
		return err
	}
	if foreground {
		return runForeground(configPath)
	}
	return startBackground(configPath)
}

func statusCommand(configPath string) error {
	statePath, err := stateFilePath(configPath)
	if err != nil {
		return err
	}
	running, st, err := currentRunningState(statePath)
	if err != nil {
		return err
	}
	if !running {
		fmt.Println("模拟器未在运行")
		return nil
	}
	fmt.Printf("模拟器运行中\n")
	fmt.Printf("PID: %d\n", st.PID)
	fmt.Printf("运行方式: %s\n", st.Mode)
	fmt.Printf("配置文件: %s\n", st.Config)
	fmt.Printf("Web管理界面: %s\n", webBaseURL(st))
	fmt.Printf("启动时间: %s\n", st.StartedAt.Format("2006-01-02 15:04:05"))
	return nil
}

// startBackground 以后台方式启动模拟器，返回后台进程 PID 与访问地址
func startBackground(configPath string) error {
	statePath, err := stateFilePath(configPath)
	if err != nil {
		return err
	}
	if running, st, err := currentRunningState(statePath); err != nil {
		return err
	} else if running {
		return fmt.Errorf("模拟器已在运行 (PID=%d, 模式=%s, Web=%s)", st.PID, st.Mode, webBaseURL(st))
	}

	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("解析配置文件路径失败: %v", err)
	}
	configManager, err := config.New(absConfig)
	if err != nil {
		return fmt.Errorf("加载配置失败: %v", err)
	}
	cfg := configManager.GetConfig()

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取可执行文件路径失败: %v", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("获取当前工作目录失败: %v", err)
	}

	logDir := filepath.Join(cwd, "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("创建日志目录失败: %v", err)
	}
	logPath := filepath.Join(logDir, daemonLogFileName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("打开后台日志文件失败: %v", err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		logFile.Close()
		return fmt.Errorf("打开空设备失败: %v", err)
	}

	cmd := exec.Command(exePath, "run", "-config", absConfig)
	cmd.Dir = cwd
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = withEnvValue(withDaemonEnv(os.Environ()), daemonLogFileEnv, logPath)
	configureDetachedProcess(cmd)

	fmt.Println("正在后台启动模拟器...")
	if err := cmd.Start(); err != nil {
		logFile.Close()
		devNull.Close()
		return fmt.Errorf("启动后台进程失败: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	logFile.Close()
	devNull.Close()

	baseURL := webBaseURLFromConfig(cfg)
	deadline := time.Now().Add(12 * time.Second)
	started := false
	var lastHealthErr error
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			removeDaemonStateIfOwned(statePath, pid)
			detail := tailFile(logPath, 12)
			if detail != "" {
				return fmt.Errorf("后台进程启动失败（PID=%d），日志 %s:\n%s", pid, logPath, detail)
			}
			return fmt.Errorf("后台进程启动失败（PID=%d），请查看日志: %s", pid, logPath)
		}
		if st, err := readDaemonState(statePath); err == nil && st.PID == pid {
			if err := httpHealthCheck(baseURL, 500*time.Millisecond); err == nil {
				started = true
				break
			} else {
				lastHealthErr = err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !started {
		_ = terminateProcess(pid)
		removeDaemonStateIfOwned(statePath, pid)
		detail := tailFile(logPath, 12)
		msg := fmt.Sprintf("后台进程未在预期时间内就绪（PID=%d，Web健康检查: %v），日志: %s", pid, lastHealthErr, logPath)
		if detail != "" {
			msg += "\n" + detail
		}
		return fmt.Errorf("%s", msg)
	}

	fmt.Printf("模拟器已在后台启动\n")
	fmt.Printf("PID: %d\n", pid)
	fmt.Printf("配置文件: %s\n", absConfig)
	fmt.Printf("Web管理界面: %s\n", baseURL)
	fmt.Printf("后台日志: %s\n", logPath)
	return nil
}

func withDaemonEnv(env []string) []string {
	return withEnvValue(env, daemonModeEnv, "1")
}

func withEnvValue(env []string, key, value string) []string {
	result := make([]string, 0, len(env)+1)
	prefix := key + "="
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			result = append(result, item)
		}
	}
	return append(result, prefix+value)
}

// tailFile 读取文件末尾最多 4KB 内容，用于后台启动失败时提示日志
func tailFile(path string, maxLines int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	const maxBytes = 4096
	start := info.Size() - maxBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
