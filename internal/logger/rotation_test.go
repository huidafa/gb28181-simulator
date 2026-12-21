package logger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotatingWriterSizeRotationAndCleanup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gb28181-simulator.log")
	fixedNow := time.Date(2026, 12, 19, 10, 30, 0, 0, time.Local)

	w, err := NewRotatingWriter(path, 20, 7)
	if err != nil {
		t.Fatalf("NewRotatingWriter() 错误: %v", err)
	}
	defer w.Close()
	w.now = func() time.Time { return fixedNow }

	oldArchive := filepath.Join(dir, "gb28181-simulator-"+fixedNow.AddDate(0, 0, -8).Format(rotatedTimeLayout)+".log")
	recentArchive := filepath.Join(dir, "gb28181-simulator-"+fixedNow.AddDate(0, 0, -2).Format(rotatedTimeLayout)+".log")
	if err := os.WriteFile(oldArchive, []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recentArchive, []byte("recent\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write([]byte("first line\n")); err != nil {
		t.Fatal(err)
	}
	// 11 + 12 > 20，触发按大小轮转
	if _, err := w.Write([]byte("second line\n")); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(oldArchive); !os.IsNotExist(err) {
		t.Fatalf("超过保留天数的归档应被清理: %s", oldArchive)
	}
	if _, err := os.Stat(recentArchive); err != nil {
		t.Fatalf("保留期内的归档不应被清理: %v", err)
	}

	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(active) != "second line\n" {
		t.Fatalf("活动日志内容错误: %q", string(active))
	}

	archives, err := filepath.Glob(filepath.Join(dir, "gb28181-simulator-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	foundFirst := false
	for _, archive := range archives {
		if archive == recentArchive {
			continue
		}
		data, err := os.ReadFile(archive)
		if err == nil && string(data) == "first line\n" {
			foundFirst = true
		}
	}
	if !foundFirst {
		t.Fatalf("未找到包含轮转前内容的归档文件: %v", archives)
	}
}

func TestRotatingWriterDailyRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gb28181-simulator.log")
	day1 := time.Date(2026, 12, 18, 23, 59, 0, 0, time.Local)
	day2 := day1.Add(2 * time.Minute)

	w, err := NewRotatingWriter(path, 1024*1024, 7)
	if err != nil {
		t.Fatalf("NewRotatingWriter() 错误: %v", err)
	}
	defer w.Close()

	current := day1
	w.now = func() time.Time { return current }
	if _, err := w.Write([]byte("day1\n")); err != nil {
		t.Fatal(err)
	}
	current = day2
	if _, err := w.Write([]byte("day2\n")); err != nil {
		t.Fatal(err)
	}

	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(active) != "day2\n" {
		t.Fatalf("跨天后活动日志应只包含新内容: %q", string(active))
	}
	archives, err := filepath.Glob(filepath.Join(dir, "gb28181-simulator-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	foundDay1 := false
	for _, archive := range archives {
		data, err := os.ReadFile(archive)
		if err == nil && string(data) == "day1\n" {
			foundDay1 = true
		}
	}
	if !foundDay1 {
		t.Fatalf("跨天轮转未生成包含前一天内容的归档: %v", archives)
	}
}

func TestRotatingWriterKeepsRedirectedHandleOnActiveFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gb28181-simulator.log")
	fixedNow := time.Date(2026, 12, 19, 10, 30, 0, 0, time.Local)

	w, err := NewRotatingWriter(path, 8, 7)
	if err != nil {
		t.Fatalf("NewRotatingWriter() 错误: %v", err)
	}
	defer w.Close()
	w.now = func() time.Time { return fixedNow }

	// 模拟后台进程由父进程重定向到同一日志文件的 stdout/stderr 句柄
	redirected, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("打开重定向句柄失败: %v", err)
	}
	defer redirected.Close()

	if _, err := w.Write([]byte("aaaa\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := redirected.Write([]byte("bbbb\n")); err != nil {
		t.Fatal(err)
	}
	// 此时文件已有 10 字节，再写 5 字节会触发轮转
	if _, err := w.Write([]byte("cccc\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := redirected.Write([]byte("dddd\n")); err != nil {
		t.Fatal(err)
	}

	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(active), "cccc\n") || !strings.Contains(string(active), "dddd\n") {
		t.Fatalf("轮转后活动文件应继续接收两个句柄的写入，实际: %q", string(active))
	}
	if strings.Contains(string(active), "aaaa\n") {
		t.Fatalf("轮转后活动文件不应包含旧内容: %q", string(active))
	}

	archives, err := filepath.Glob(filepath.Join(dir, "gb28181-simulator-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	foundOld := false
	for _, archive := range archives {
		data, err := os.ReadFile(archive)
		if err == nil && strings.Contains(string(data), "aaaa\n") && strings.Contains(string(data), "bbbb\n") {
			foundOld = true
		}
	}
	if !foundOld {
		t.Fatalf("轮转归档应包含重定向句柄此前写入的内容: %v", archives)
	}
}
