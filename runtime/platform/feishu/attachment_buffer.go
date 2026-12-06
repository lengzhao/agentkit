package feishu

import (
	"io"
	"sync"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/platform/common"
)

type attachmentKey struct{ Session, User string }
type attachmentEntry struct {
	route        replyContext
	owner        agentkit.SessionID
	attachments  []common.PresavedAttachment
	uploads      []agentkit.InboundUpload
	timer        *time.Timer
	generation   uint64
	savedOffset  uint64
	uploadOffset uint64
}

// All methods ending in Locked require attachmentMu. Both native buffering
// policies share expiry and resource ownership, while saved paths remain pinned.
func (p *Platform) attachmentEntryLocked(key attachmentKey, route replyContext, owner agentkit.SessionID) *attachmentEntry {
	if p.attachments == nil {
		p.attachments = make(map[attachmentKey]*attachmentEntry)
	}
	entry := p.attachments[key]
	if entry == nil {
		entry = &attachmentEntry{route: route, owner: owner}
		p.attachments[key] = entry
	}
	return entry
}
func (p *Platform) resetAttachmentTimerLocked(key attachmentKey, entry *attachmentEntry) {
	entry.generation++
	generation := entry.generation
	if entry.timer != nil {
		entry.timer.Stop()
	}
	entry.timer = time.AfterFunc(p.pendingAttachTTL(), func() {
		p.attachmentMu.Lock()
		defer p.attachmentMu.Unlock()
		if p.attachments[key] != entry || entry.generation != generation {
			return
		}
		p.removeAttachmentLocked(key, entry)
	})
}
func (p *Platform) removeAttachmentLocked(key attachmentKey, entry *attachmentEntry) {
	delete(p.attachments, key)
	entry.timer.Stop()
	common.ReleaseInboundUploads(agentkit.MessageEvent{Uploads: entry.uploads})
}
func (p *Platform) flushAttachments() {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	for key, entry := range p.attachments {
		p.removeAttachmentLocked(key, entry)
	}
}

// A queue owns a separate lease from the buffer. Expiry, /new, or shutdown can
// release the buffer without invalidating a queue delivery; rejection releases
// only the queue lease, so the original input remains available for retry.
type uploadReference struct {
	mu     sync.Mutex
	source agentkit.InboundUploadSource
	refs   int
}
type retainedUpload struct {
	ref  *uploadReference
	once sync.Once
	err  error
}

func newRetainedUpload(source agentkit.InboundUploadSource) *retainedUpload {
	return &retainedUpload{ref: &uploadReference{source: source, refs: 1}}
}
func (s *retainedUpload) retain() *retainedUpload {
	s.ref.mu.Lock()
	defer s.ref.mu.Unlock()
	s.ref.refs++
	return &retainedUpload{ref: s.ref}
}
func (s *retainedUpload) Open() (io.ReadCloser, error) {
	s.ref.mu.Lock()
	defer s.ref.mu.Unlock()
	return s.ref.source.Open()
}
func (s *retainedUpload) Close() error {
	s.once.Do(func() {
		s.ref.mu.Lock()
		defer s.ref.mu.Unlock()
		s.ref.refs--
		if s.ref.refs == 0 {
			s.err = s.ref.source.Close()
		}
	})
	return s.err
}

func (p *Platform) commitSavedAttachments(key attachmentKey, entry *attachmentEntry, count int, offset uint64) {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	if entry == nil || p.attachments[key] != entry || entry.savedOffset != offset {
		return
	}
	entry.attachments = entry.attachments[count:]
	entry.savedOffset += uint64(count)
	if len(entry.attachments) == 0 && len(entry.uploads) == 0 {
		p.removeAttachmentLocked(key, entry)
	}
}
