package webrtc

import (
	"sync"
	"time"
)

// VideoSample is an encoded H.264 fragment and the time it left capture.
type VideoSample struct {
	Data       []byte
	CapturedAt time.Time
}

// VideoSubscription shares the WebRTC encoder reader without opening another
// connection to the single-client capture socket.
type VideoSubscription struct {
	C       <-chan VideoSample
	manager *WebRTCManager
	id      uint64
	once    sync.Once
	stop    chan struct{}
}

func SubscribeVideo() *VideoSubscription {
	m := getManager()
	m.mutex.Lock()
	m.nextSinkID++
	id := m.nextSinkID
	ch := make(chan VideoSample, 32)
	m.videoSinks[id] = ch
	m.mutex.Unlock()
	m.RequestKeyframe()
	m.StartVideoStream()
	sub := &VideoSubscription{C: ch, manager: m, id: id, stop: make(chan struct{})}
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-sub.stop:
				return
			case <-ticker.C:
				m.StartVideoStream()
			}
		}
	}()
	return sub
}

func (s *VideoSubscription) RequestKeyframe() { s.manager.RequestKeyframe() }
func (s *VideoSubscription) Close() {
	s.once.Do(func() {
		close(s.stop)
		s.manager.mutex.Lock()
		delete(s.manager.videoSinks, s.id)
		s.manager.mutex.Unlock()
	})
}
func (m *WebRTCManager) hasVideoConsumers() bool {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return len(m.clients) > 0 || len(m.videoSinks) > 0
}
func (m *WebRTCManager) publishVideo(frame videoFrame) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	sample := VideoSample{Data: frame.data, CapturedAt: frame.capturedAt}
	for _, ch := range m.videoSinks {
		select {
		case ch <- sample:
		default:
			// A broken P-frame chain needs a new keyframe after queue overflow.
			draining := true
			for draining {
				select {
				case <-ch:
				default:
					draining = false
				}
			}
			m.RequestKeyframe()
		}
	}
}
