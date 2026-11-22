package main

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// Leave a separate allowance for local subtitle files required by IINA.
const (
	cacheLimit     = 4 << 30
	subtitleBudget = 64 << 20
)

// Each entry reserves its entire piece (rounded to filesystem blocks) before
// the first chunk is written. Only verified pieces enter the eviction queue:
// the torrent library still owns the pending chunk bitmap of incomplete ones.
type pieceCache struct {
	dir            string
	limit, used    int64
	uncheckedBytes int64
	onWriteFailure func(error)
	checkSpace     func(string) error
	mu             sync.Mutex
	entries        map[pieceKey]*cacheEntry
	lru            list.List
	evicted        map[pieceKey]struct{}
}

type pieceKey struct {
	hash  metainfo.Hash
	index int
}
type cacheEntry struct {
	path     string
	cost     int64
	verified *list.Element
}

type cachedPiece struct {
	cache *pieceCache
	key   pieceKey
	size  int64
}

func newStreamStorage(dir string) *pieceCache {
	return &pieceCache{
		dir: dir, limit: cacheLimit - subtitleBudget, checkSpace: checkDiskReserve,
		entries: make(map[pieceKey]*cacheEntry), evicted: make(map[pieceKey]struct{}),
	}
}

func (c *pieceCache) OpenTorrent(_ context.Context, info *metainfo.Info, hash metainfo.Hash) (storage.TorrentImpl, error) {
	if info.PieceLength > c.limit {
		return storage.TorrentImpl{}, fmt.Errorf("piece length %d exceeds cache capacity", info.PieceLength)
	}
	return storage.TorrentImpl{
		NewReader: func() storage.TorrentReader { return verifiedReader{c, hash, info} },
		Piece:     func(p metainfo.Piece) storage.PieceImpl { return cachedPiece{c, pieceKey{hash, p.Index()}, p.Length()} },
		Close: func() error {
			c.mu.Lock()
			defer c.mu.Unlock()
			for key, e := range c.entries {
				if key.hash == hash && e.verified == nil {
					if err := c.remove(key, e); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}, nil
}

func (c *pieceCache) Close() error { return nil } // main owns session directory cleanup

func (c *pieceCache) remove(key pieceKey, e *cacheEntry) error {
	if err := os.Remove(e.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if e.verified != nil {
		c.lru.Remove(e.verified)
		c.evicted[key] = struct{}{}
	}
	c.used -= e.cost
	delete(c.entries, key)
	return nil
}

func checkDiskReserve(dir string) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return err
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < 8<<30 {
		return errors.New("torrent streaming requires 8 GiB of free disk space")
	}
	return nil
}

func (p cachedPiece) WriteAt(b []byte, off int64) (n int, err error) {
	c := p.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		if err != nil && c.onWriteFailure != nil {
			c.onWriteFailure(err)
		}
	}()
	if c.uncheckedBytes <= 0 {
		if err := c.checkSpace(c.dir); err != nil {
			return 0, err
		}
		c.uncheckedBytes = 4 << 20
	}
	c.uncheckedBytes -= int64(len(b))
	e := c.entries[p.key]
	if e == nil {
		cost := (p.size + 4095) &^ int64(4095)
		for c.used+cost > c.limit {
			victim := c.lru.Front()
			if victim == nil {
				return 0, fmt.Errorf("torrent cache full of incomplete pieces")
			}
			key := victim.Value.(pieceKey)
			if err := c.remove(key, c.entries[key]); err != nil {
				return 0, err
			}
		}
		e = &cacheEntry{cost: cost, path: filepath.Join(c.dir, fmt.Sprintf("%s-%d.piece", p.key.hash.HexString(), p.key.index))}
		c.entries[p.key] = e
		c.used += cost
	}
	f, err := os.OpenFile(e.path, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return 0, err
	}
	n, err = f.WriteAt(b, off)
	return n, errors.Join(err, f.Close())
}

// Hash verification uses Piece.ReadAt on incomplete data. Playback and
// peer uploads must only see verified bytes, even if the client's cached
// completion bit briefly outlives eviction and a partial re-download.
type verifiedReader struct {
	cache *pieceCache
	hash  metainfo.Hash
	info  *metainfo.Info
}

func (r verifiedReader) Close() error { return nil }

func (r verifiedReader) ReadAt(b []byte, off int64) (int, error) {
	var total int
	for len(b) > 0 {
		idx := int(off / r.info.PieceLength)
		if idx >= r.info.NumPieces() {
			return total, io.EOF
		}
		p := cachedPiece{r.cache, pieceKey{r.hash, idx}, r.info.Piece(idx).Length()}
		within := off % r.info.PieceLength
		end := min(int64(len(b)), p.size-within)
		if end <= 0 {
			return total, io.EOF
		}
		n, err := p.readAt(b[:end], within, true)
		off += int64(n)
		total += n
		if err != nil {
			return total, err
		}
		b = b[n:]
	}
	return total, nil
}

func (p cachedPiece) ReadAt(b []byte, off int64) (int, error) { return p.readAt(b, off, false) }

func (p cachedPiece) readAt(b []byte, off int64, verifiedOnly bool) (int, error) {
	c := p.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[p.key]
	if e == nil || (verifiedOnly && e.verified == nil) {
		return 0, os.ErrNotExist
	}
	if e.verified != nil {
		c.lru.MoveToBack(e.verified)
	}
	f, err := os.Open(e.path)
	if err != nil {
		return 0, err
	}
	n, err := f.ReadAt(b, off)
	f.Close()
	return n, err
}

func (p cachedPiece) Completion() storage.Completion {
	c := p.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[p.key]
	return storage.Completion{Ok: true, Complete: e != nil && e.verified != nil}
}

func (p cachedPiece) MarkComplete() error {
	c := p.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[p.key]
	if e == nil {
		return io.ErrUnexpectedEOF
	}
	if e.verified == nil {
		e.verified = c.lru.PushBack(p.key)
	}
	return nil
}

func (p cachedPiece) MarkNotComplete() error {
	c := p.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[p.key]; e != nil && e.verified != nil {
		c.lru.Remove(e.verified)
		e.verified = nil
	}
	return nil
}

// Called outside storage I/O: UpdateCompletion takes the torrent client's
// lock, which may already be held by anacrolix during a storage callback.
func (c *pieceCache) takeEvictions() map[pieceKey]struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.evicted) == 0 {
		return nil
	}
	keys := c.evicted
	c.evicted = make(map[pieceKey]struct{})
	return keys
}
