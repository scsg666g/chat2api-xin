package service

import (
	"context"
	"errors"
	"log"
	"os"
	"sort"
	"time"
)

// Check the setting and new writes without walking the gallery on every save.
// Only a fresh filesystem measurement can authorize deletion. The periodic
// recount also picks up files added outside this process.
func (s *ImageService) watchLocalUsage(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var limit, used int64
	var recount time.Time
	for {
		now := time.Now()
		next := s.config.ImageCleanupBytes()
		written := s.localWritten.Swap(0)
		if next > 0 && (next != limit || !now.Before(recount) || written > 0 && used+written > next) {
			var err error
			used, err = s.cleanupBySize(ctx, next)
			recount = now.Add(30 * time.Minute)
			if err != nil && ctx.Err() == nil {
				log.Printf("本机图片容量清理失败: %v", err)
				recount = now.Add(time.Minute)
			}
		} else if next > 0 {
			used += written
		}
		limit = next
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Each crossing releases a full threshold, rounded up to whole files.
// Keep the newest result available even when a single image exceeds the limit.
func (s *ImageService) cleanupBySize(ctx context.Context, limit int64) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	s.maintenance.Lock()
	defer s.maintenance.Unlock()
	items, err := s.localImages()
	if err != nil {
		return 0, err
	}
	var used int64
	s.mu.Lock()
	ready := items[:0]
	for _, file := range items {
		if s.writing[file.rel] == 0 {
			used += file.info.Size()
			ready = append(ready, file)
		}
	}
	s.mu.Unlock()
	if used <= limit || len(ready) < 2 {
		return used, nil
	}
	started := time.Now()
	before, deleted := used, 0
	// Walk returns lexical order, which also breaks ties for equal mtimes.
	sort.SliceStable(ready, func(i, j int) bool {
		return ready[i].info.ModTime().Before(ready[j].info.ModTime())
	})
	ready = ready[:len(ready)-1]
	target := limit
	for len(ready) > 0 {
		if err := ctx.Err(); err != nil {
			return used, err
		}
		if s.config.ImageCleanupBytes() != limit {
			break
		}
		// Keep the index and filesystem in sync without holding the gallery
		// lock across thousands of deletes. Never call WebDAV Delete here.
		n := 0
		for planned := int64(0); n < min(128, len(ready)) && planned < target; n++ {
			planned += ready[n].info.Size()
		}
		released, count, err := s.removeLocalBatch(ctx, ready[:n], limit)
		deleted += count
		used -= released
		target -= released
		if err != nil {
			return used, err
		}
		ready = ready[n:]
		if target <= 0 {
			// A large last file may already have taken us below the limit.
			if used <= limit {
				break
			}
			target = limit
		}
	}
	if deleted > 0 {
		log.Printf("本机图片容量清理完成 limit_bytes=%d deleted=%d freed_bytes=%d remaining_bytes=%d elapsed_ms=%d",
			limit, deleted, before-used, used, time.Since(started).Milliseconds())
	}
	return used, nil
}

func (s *ImageService) removeLocalBatch(ctx context.Context, files []localImage, limit int64) (int64, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var freed int64
	var removed []string
	var failure error
	for _, file := range files {
		if ctx.Err() != nil || s.config.ImageCleanupBytes() != limit {
			break
		}
		if s.writing[file.rel] != 0 {
			continue
		}
		info, err := os.Lstat(file.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			failure = err
			break
		}
		if !os.SameFile(file.info, info) || info.Size() != file.info.Size() || !info.ModTime().Equal(file.info.ModTime()) {
			continue
		}
		if err := os.Remove(file.path); err != nil {
			failure = err
			break
		}
		freed += info.Size()
		removed = append(removed, file.rel)
		if thumb, err := s.thumbnailPath(file.rel); err == nil {
			if err := os.Remove(thumb); err != nil && !errors.Is(err, os.ErrNotExist) {
				failure = err
				break
			}
		}
	}
	if s.repo != nil && len(removed) != 0 {
		failure = errors.Join(failure, s.repo.DropLocalImages(context.WithoutCancel(ctx), removed))
	}
	return freed, len(removed), errors.Join(failure, ctx.Err())
}
