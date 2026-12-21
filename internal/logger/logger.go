package logger

import (
	"bufio"
	"log"
	"os"
	"strings"
)

// SetupLogger 设置日志记录器
func SetupLogger(logLevel string, logDir string) *log.Logger {
	// 使用Go标准库的日志包
	logger := log.New(os.Stdout, "", log.Ldate|log.Ltime|log.Lshortfile)

	// logLevel参数暂时不使用，因为标准库不支持日志级别过滤
	// 但保留参数以保持接口一致性

	return logger
}

// GetLogFilePath 获取当前日志文件路径（已废弃）
func GetLogFilePath(logDir string) string {
	return ""
}

// LogEntry 日志条目结构
type LogEntry struct {
	Time  string `json:"time"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

// ReadRecentLogs 读取最近的日志条目
func ReadRecentLogs(logFilePath string, limit int) ([]LogEntry, error) {
	file, err := os.Open(logFilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return []LogEntry{}, nil
		}
		return nil, err
	}
	defer file.Close()

	// 读取所有行
	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}

	// 取最后limit行
	startIndex := 0
	if len(lines) > limit {
		startIndex = len(lines) - limit
	}
	lines = lines[startIndex:]

	// 解析日志条目
	entries := make([]LogEntry, 0, len(lines))
	for _, line := range lines {
		if entry := ParseLogLine(line); entry != nil {
			entries = append(entries, *entry)
		}
	}

	return entries, nil
}

// ParseLogLine 解析单行日志
func ParseLogLine(line string) *LogEntry {
	if line == "" {
		return nil
	}

	entry := &LogEntry{
		Level: "info",
		Msg:   "",
		Time:  "",
	}

	// 解析时间字段
	if timeStart := strings.Index(line, `time="`); timeStart != -1 {
		timeStart += 6 // 跳过 'time="'
		if timeEnd := strings.Index(line[timeStart:], `"`); timeEnd != -1 {
			entry.Time = line[timeStart : timeStart+timeEnd]
		}
	}

	// 解析级别字段
	if levelStart := strings.Index(line, "level="); levelStart != -1 {
		levelStart += 6 // 跳过 'level='
		levelEnd := len(line)
		// 查找下一个空格或结束
		if nextSpace := strings.Index(line[levelStart:], " "); nextSpace != -1 {
			levelEnd = levelStart + nextSpace
		}
		// 处理可能存在的换行符或其他特殊字符
		levelStr := line[levelStart:levelEnd]
		levelStr = strings.TrimSpace(levelStr)
		// 移除可能的换行符或特殊字符
		levelStr = strings.SplitN(levelStr, "\n", 2)[0]
		levelStr = strings.SplitN(levelStr, "\r", 2)[0]
		entry.Level = levelStr
	}

	// 解析消息字段
	if msgStart := strings.Index(line, `msg="`); msgStart != -1 {
		msgStart += 5 // 跳过 'msg="'
		if msgEnd := strings.LastIndex(line[msgStart:], `"`); msgEnd != -1 {
			entry.Msg = line[msgStart : msgStart+msgEnd]
		}
	}

	// 如果解析失败，使用整行作为消息
	if entry.Msg == "" {
		entry.Msg = line
	}

	// 验证时间格式是否有效
	if entry.Time != "" {
		// 检查时间格式是否符合 "YYYY-MM-DD HH:MM:SS"
		if len(entry.Time) < 19 {
			entry.Time = ""
		}
	}

	// 如果时间无效，尝试从行首提取时间
	if entry.Time == "" {
		// 尝试提取行首的时间戳
		parts := strings.SplitN(line, " ", 2)
		if len(parts) > 0 {
			// 检查是否为时间戳格式
			part := strings.TrimSpace(parts[0])
			if len(part) >= 19 && strings.Contains(part, ":") && strings.Contains(part, "-") {
				entry.Time = part
			}
		}
	}

	// 确保级别字段有效
	if entry.Level == "" {
		entry.Level = "info"
	}

	return entry
}
