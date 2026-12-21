package camera

import (
	"fmt"

	"gb28181-camera-simulator/internal/file"
	"gb28181-camera-simulator/pkg/thumbnail"
)

// thumbnailCacheEntry 单文件缩略图缓存项；同一文件的并发请求通过 done 合并等待
type thumbnailCacheEntry struct {
	key  string
	data []byte
	err  error
	done chan struct{}
}

const thumbnailConcurrency = 2

// getFileThumbnail 获取文件缩略图，首次请求时生成并缓存；限制并发解码数量避免占满 CPU
func (c *CameraSimulator) getFileThumbnail(info *file.FileInfo) ([]byte, error) {
	if info == nil {
		return nil, fmt.Errorf("文件信息为空")
	}
	key := fmt.Sprintf("%s|%d|%d", info.ID, info.Size, info.UploadTime.UnixNano())

	c.thumbMu.Lock()
	if c.thumbCache == nil {
		c.thumbCache = make(map[string]*thumbnailCacheEntry)
	}
	if c.thumbSem == nil {
		c.thumbSem = make(chan struct{}, thumbnailConcurrency)
	}
	if entry, ok := c.thumbCache[info.ID]; ok && entry.key == key {
		c.thumbMu.Unlock()
		<-entry.done
		return entry.data, entry.err
	}
	entry := &thumbnailCacheEntry{key: key, done: make(chan struct{})}
	c.thumbCache[info.ID] = entry
	sem := c.thumbSem
	c.thumbMu.Unlock()

	sem <- struct{}{}
	data, err := thumbnail.GenerateFromRTPDump(info.Path, thumbnail.DefaultMaxWidth, thumbnail.DefaultMaxHeight, thumbnail.DefaultJPEGQuality)
	<-sem

	entry.data = data
	entry.err = err
	close(entry.done)
	return data, err
}

// invalidateFileThumbnail 文件删除后清理缩略图缓存
func (c *CameraSimulator) invalidateFileThumbnail(fileID string) {
	c.thumbMu.Lock()
	if c.thumbCache != nil {
		delete(c.thumbCache, fileID)
	}
	c.thumbMu.Unlock()
}
