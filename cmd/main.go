package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"gb28181-camera-simulator/internal/camera"
	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/internal/logger"
)

const (
	appName          = "GB28181模拟摄像头"
	appVersion       = "1.1.0"
	daemonModeEnv    = "GB28181_SIMULATOR_DAEMON"
	daemonLogFileEnv = "GB28181_SIMULATOR_LOG_FILE"
)

func printVersion() {
	fmt.Printf("%s v%s\n", appName, appVersion)
	fmt.Println("基于Go语言的GB28181-2016国标协议模拟摄像头系统")
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `%s v%s

用法:
  gb28181-simulator [command] [options]

命令:
  run        前台运行模拟设备（默认命令）
  start      以后台方式启动模拟设备
  stop       停止正在运行的模拟设备
  restart    重启模拟设备（默认后台运行，使用 -foreground 前台运行）
  status     查看模拟设备运行状态
  version    显示版本信息

选项:
  -config string   配置文件路径（默认 "config/config.yaml"）
  -foreground      restart 时在前台运行新进程
  -version         显示版本信息

示例:
  gb28181-simulator run -config config/config.yaml
  gb28181-simulator start
  gb28181-simulator status
  gb28181-simulator restart
  gb28181-simulator stop
`, appName, appVersion)
}

func main() {
	args := os.Args[1:]
	command := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "run", "start", "stop", "restart", "status":
			command = args[0]
			args = args[1:]
		case "version":
			command = "version"
			args = args[1:]
		case "help":
			printUsage()
			return
		default:
			fmt.Fprintf(os.Stderr, "未知命令: %s\n\n", args[0])
			printUsage()
			os.Exit(2)
		}
	}

	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var configPath string
	var showVersion bool
	var foreground bool
	fs.StringVar(&configPath, "config", "config/config.yaml", "配置文件路径")
	fs.BoolVar(&showVersion, "version", false, "显示版本信息")
	fs.BoolVar(&foreground, "foreground", false, "restart 时在前台运行")
	fs.Usage = printUsage
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}

	if command == "version" || showVersion {
		printVersion()
		return
	}

	var err error
	switch command {
	case "run":
		err = runForeground(configPath)
	case "start":
		err = startBackground(configPath)
	case "stop":
		err = stopCommand(configPath)
	case "restart":
		err = restartCommand(configPath, foreground)
	case "status":
		err = statusCommand(configPath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
}

// runForeground 在前台运行模拟器，直到收到中断信号或本机停止请求
func runForeground(configPath string) error {
	statePath, err := stateFilePath(configPath)
	if err != nil {
		return fmt.Errorf("计算状态文件路径失败: %v", err)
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

	// 加载配置
	configManager, err := config.New(configPath)
	if err != nil {
		return fmt.Errorf("加载配置失败: %v", err)
	}
	cfg := configManager.GetConfig()

	// 初始化日志：前台输出到终端，后台输出到轮转日志文件
	logger, closeLog := setupRunLogger(cfg)
	defer closeLog()
	logger.Println("启动", appName, "v"+appVersion)
	logger.Println("配置加载成功:", configPath)

	// 确保必要的目录存在
	ensureDirectories(cfg, configPath, logger)

	// 创建摄像头模拟器
	simulator, err := camera.New(cfg, configManager, logger)
	if err != nil {
		return fmt.Errorf("创建摄像头模拟器失败: %v", err)
	}

	// 启动模拟器
	if err := simulator.Start(); err != nil {
		return fmt.Errorf("启动摄像头模拟器失败: %v", err)
	}

	// 本机停止请求（命令行 stop/restart 通过 HTTP 控制接口触发）
	shutdownCh := make(chan struct{}, 1)
	simulator.SetShutdownFunc(func() {
		select {
		case shutdownCh <- struct{}{}:
		default:
		}
	})

	mode := "foreground"
	if os.Getenv(daemonModeEnv) == "1" {
		mode = "background"
	}
	if err := writeDaemonState(statePath, absConfig, cfg, mode, os.Getpid()); err != nil {
		logger.Printf("写入运行状态文件失败: %v\n", err)
	} else {
		defer removeDaemonStateIfOwned(statePath, os.Getpid())
	}

	logger.Println("系统启动完成")
	logger.Printf("Web管理界面: http://localhost:%d\n", cfg.Server.WebPort)
	if mode == "background" {
		logger.Printf("后台进程 PID: %d\n", os.Getpid())
	}

	// 等待中断信号或本机停止请求
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	select {
	case sig := <-sigChan:
		logger.Printf("收到信号 %v，开始优雅关闭...\n", sig)
	case <-shutdownCh:
		logger.Println("收到停止请求，开始优雅关闭...")
	}

	// 停止模拟器
	if err := simulator.Stop(); err != nil {
		logger.Printf("停止摄像头模拟器失败: %v\n", err)
	}

	logger.Println("系统已安全关闭")
	return nil
}

// setupRunLogger 初始化运行日志：
// 后台进程通过环境变量指定日志文件并启用按天/按大小轮转；前台保持输出到标准输出。
func setupRunLogger(cfg *config.Config) (*log.Logger, func()) {
	logPath := strings.TrimSpace(os.Getenv(daemonLogFileEnv))
	if logPath == "" {
		l := logger.SetupLogger("info", "logs")
		l.SetPrefix("[INFO] ")
		return l, func() {}
	}
	rw, err := logger.NewRotatingWriter(logPath, int64(cfg.Server.LogMaxSizeMB)*1024*1024, cfg.Server.LogMaxAgeDays)
	if err != nil {
		l := logger.SetupLogger("info", "logs")
		l.SetPrefix("[INFO] ")
		l.Printf("初始化日志文件 %s 失败，日志改输出到标准输出: %v\n", logPath, err)
		return l, func() {}
	}
	l := log.New(rw, "[INFO] ", log.Ldate|log.Ltime|log.Lshortfile)
	return l, func() { _ = rw.Close() }
}

// ensureDirectories 确保必要的目录存在
func ensureDirectories(cfg *config.Config, configPath string, logger *log.Logger) {
	directories := []string{
		cfg.Server.DataDir,
		cfg.Files.UploadDir,
		filepath.Dir(configPath),
		"logs",
		"web/static",
		"web/templates",
	}

	for _, dir := range directories {
		if err := os.MkdirAll(dir, 0755); err != nil {
			logger.Printf("创建目录 %s 失败: %v\n", dir, err)
		}
	}
}
