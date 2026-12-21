package sip

import (
	"net"
	"time"

	"gb28181-camera-simulator/internal/config"
)

// session 单个 Call-ID 对应的 SIP 会话与媒体流状态。
// 按 Call-ID 管理，支持一个设备下多个通道同时保持点播会话。
type session struct {
	callID     string
	channelID  string
	ssrc       uint32
	toTag      string
	startTime  time.Time
	inviteCSeq int
	targetIP   string
	targetPort int

	remoteTag    string
	remoteURI    string
	remoteTarget string
	localURI     string
	remoteAddr   *net.UDPAddr

	pendingAckCSeq int
	pendingAckResp string
	pendingAckAddr *net.UDPAddr
	ackTimer       *time.Timer
	ackDeadline    time.Time

	expires     int
	expiresAt   time.Time
	expireTimer *time.Timer
}

// stopTimers 停止会话相关定时器并清理待确认状态（调用方需持有 Agent.mu）
func (s *session) stopTimers() {
	if s.ackTimer != nil {
		s.ackTimer.Stop()
		s.ackTimer = nil
	}
	s.pendingAckCSeq = 0
	s.pendingAckResp = ""
	s.pendingAckAddr = nil
	s.ackDeadline = time.Time{}

	if s.expireTimer != nil {
		s.expireTimer.Stop()
		s.expireTimer = nil
	}
	s.expires = 0
	s.expiresAt = time.Time{}
}

// clearSessionLocked 按 Call-ID 移除并清理会话（调用方需持有 a.mu），返回被清理的会话
func (a *Agent) clearSessionLocked(callID string) *session {
	s, ok := a.sessions[callID]
	if !ok {
		return nil
	}
	delete(a.sessions, callID)
	s.stopTimers()
	return s
}

// clearAllSessionsLocked 清理全部会话并停止其定时器（调用方需持有 a.mu）
func (a *Agent) clearAllSessionsLocked() []*session {
	cleared := make([]*session, 0, len(a.sessions))
	for callID, s := range a.sessions {
		s.stopTimers()
		cleared = append(cleared, s)
		delete(a.sessions, callID)
	}
	return cleared
}

// clearSessionIfLocked 仅当指定 Call-ID 的会话仍存在时清理（调用方需持有 a.mu）
func (a *Agent) clearSessionIfLocked(callID string) bool {
	return a.clearSessionLocked(callID) != nil
}

// installSessionLocked 登记新会话；同通道已有其它会话时先移除并返回，供上层结束旧媒体流。
// 不同通道的会话互不影响（调用方需持有 a.mu）。
func (a *Agent) installSessionLocked(sess *session) []*session {
	replaced := make([]*session, 0)
	for id, existing := range a.sessions {
		if id == sess.callID {
			continue
		}
		if sess.channelID != "" && existing.channelID == sess.channelID {
			existing.stopTimers()
			replaced = append(replaced, existing)
			delete(a.sessions, id)
		}
	}
	if old, ok := a.sessions[sess.callID]; ok {
		old.stopTimers()
		delete(a.sessions, sess.callID)
	}
	a.sessions[sess.callID] = sess
	return replaced
}

// sessionSnapshot 复制指定 Call-ID 的会话状态，避免锁外使用内部指针
func (a *Agent) sessionSnapshot(callID string) (session, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, ok := a.sessions[callID]
	if !ok {
		return session{}, false
	}
	return *s, true
}

// sessionsSnapshot 复制当前全部或指定通道的会话状态
func (a *Agent) sessionsSnapshot(channelID string) []session {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if channelID == "" || s.channelID == channelID {
			out = append(out, *s)
		}
	}
	return out
}

// UpdateChannels 更新通道列表（用于 Catalog 应答及 INVITE 通道路由）
func (a *Agent) UpdateChannels(channels []config.ChannelConfig) {
	copied := make([]config.ChannelConfig, len(channels))
	copy(copied, channels)
	a.mu.Lock()
	a.channels = copied
	a.mu.Unlock()
}

// channelsSnapshot 获取通道配置副本
func (a *Agent) channelsSnapshot() []config.ChannelConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]config.ChannelConfig, len(a.channels))
	copy(out, a.channels)
	return out
}

// ChannelIDs 返回当前配置的通道 ID 列表
func (a *Agent) ChannelIDs() []string {
	channels := a.channelsSnapshot()
	ids := make([]string, 0, len(channels))
	for _, ch := range channels {
		ids = append(ids, ch.ID)
	}
	return ids
}
