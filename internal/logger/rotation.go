package logger

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultLogMaxSizeBytes 默认单个日志文件最大 10MB。
	DefaultLogMaxSizeBytes int64 = 10 * 1024 * 1024
	// DefaultLogMaxAgeDays 默认保留最近 7 天的轮转日志。
	DefaultLogMaxAgeDays = 7

	rotatedTimeLayout   = "20060102-150405.000"
	rotateRetryInterval = 30 * time.Second
)

// RotatingWriter 按天和按大小轮转的日志写入器。
// 轮转时先把当前活动日志复制为带时间戳的归档文件，再原地截断活动文件；
// 这样后台进程中由父进程重定向到同一日志文件的 stdout/stderr 句柄
// 在轮转后仍指向同一个活动文件，不需要重启进程。
// 写句柄使用 O_APPEND 保证追加原子性，维护句柄仅用于 Stat/Truncate
// （Windows 上 O_APPEND 句柄不允许直接 Truncate）。复制归档到截断之间
// 若有外部句柄恰好追加写入，该极小窗口内的输出可能丢失。
type RotatingWriter struct {
	mu            sync.Mutex
	path          string
	dir           string
	base          string
	ext           string
	maxSize       int64
	maxAgeDays    int
	writeFile     *os.File
	maintainFile  *os.File
	curDate       string
	size          int64
	rotateRetryAt time.Time
	now           func() time.Time
}

// NewRotatingWriter 创建轮转日志写入器。
// maxSizeBytes <= 0 时使用默认 10MB，maxAgeDays <= 0 时使用默认 7 天。
func NewRotatingWriter(path string, maxSizeBytes int64, maxAgeDays int) (*RotatingWriter, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("日志文件路径不能为空")
	}
	if maxSizeBytes <= 0 {
		maxSizeBytes = DefaultLogMaxSizeBytes
	}
	if maxAgeDays <= 0 {
		maxAgeDays = DefaultLogMaxAgeDays
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %w", err)
	}
	writeFile, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, fmt.Errorf("打开日志文件失败: %w", err)
	}
	maintainFile, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		_ = writeFile.Close()
		return nil, fmt.Errorf("打开日志维护句柄失败: %w", err)
	}

	ext := filepath.Ext(path)
	base := strings.TrimSuffix(filepath.Base(path), ext)
	w := &RotatingWriter{
		path:         path,
		dir:          dir,
		base:         base,
		ext:          ext,
		maxSize:      maxSizeBytes,
		maxAgeDays:   maxAgeDays,
		writeFile:    writeFile,
		maintainFile: maintainFile,
		now:          time.Now,
	}
	if info, err := writeFile.Stat(); err == nil {
		w.size = info.Size()
		if w.size > 0 {
			w.curDate = info.ModTime().Format("20060102")
		}
	}
	w.cleanupLocked(w.now())
	return w, nil
}

// Write 写入日志，并在跨天或超过大小上限时先执行轮转。
func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.writeFile == nil {
		return 0, os.ErrClosed
	}
	now := w.now()
	today := now.Format("20060102")
	if info, err := w.writeFile.Stat(); err == nil {
		w.size = info.Size()
	}

	if w.size > 0 && !now.Before(w.rotateRetryAt) {
		dateChanged := w.curDate != "" && w.curDate != today
		tooLarge := w.maxSize > 0 && w.size+int64(len(p)) > w.maxSize
		if dateChanged || tooLarge {
			if err := w.rotateLocked(now); err == nil {
				w.curDate = today
				w.rotateRetryAt = time.Time{}
			} else {
				// 轮转失败时退避 30 秒再重试，避免每条日志都复制大文件
				w.rotateRetryAt = now.Add(rotateRetryInterval)
			}
		}
	}

	n, err := w.writeFile.Write(p)
	if n > 0 {
		w.size += int64(n)
		if w.curDate == "" {
			w.curDate = today
		}
	}
	return n, err
}

// Close 关闭活动日志文件。
func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var errs []error
	if w.writeFile != nil {
		errs = append(errs, w.writeFile.Close())
		w.writeFile = nil
	}
	if w.maintainFile != nil {
		errs = append(errs, w.maintainFile.Close())
		w.maintainFile = nil
	}
	return errors.Join(errs...)
}

func (w *RotatingWriter) rotateLocked(now time.Time) error {
	if w.size <= 0 {
		w.curDate = now.Format("20060102")
		return nil
	}
	archivePath, err := w.archivePathLocked(now)
	if err != nil {
		return err
	}
	if err := copyFileContents(w.path, archivePath); err != nil {
		return err
	}
	if err := w.maintainFile.Truncate(0); err != nil {
		_ = os.Remove(archivePath)
		return err
	}
	w.size = 0
	w.curDate = now.Format("20060102")
	w.cleanupLocked(now)
	return nil
}

func (w *RotatingWriter) archivePathLocked(now time.Time) (string, error) {
	stamp := now.Format(rotatedTimeLayout)
	name := fmt.Sprintf("%s-%s%s", w.base, stamp, w.ext)
	path := filepath.Join(w.dir, name)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path, nil
	}
	for i := 1; i < 1000; i++ {
		name = fmt.Sprintf("%s-%s-%d%s", w.base, stamp, i, w.ext)
		path = filepath.Join(w.dir, name)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return path, nil
		}
	}
	return "", fmt.Errorf("无法生成日志归档文件名")
}

// cleanupLocked 删除超过保留天数的轮转日志文件。
func (w *RotatingWriter) cleanupLocked(now time.Time) {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	prefix := w.base + "-"
	cutoff := now.AddDate(0, 0, -w.maxAgeDays)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, w.ext) {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(name, prefix), w.ext)
		if len(rest) < len(rotatedTimeLayout) {
			continue
		}
		ts, err := time.ParseInLocation(rotatedTimeLayout, rest[:len(rotatedTimeLayout)], time.Local)
		if err != nil {
			continue
		}
		if ts.Before(cutoff) {
			_ = os.Remove(filepath.Join(w.dir, name))
		}
	}
}

func copyFileContents(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return nil
}
