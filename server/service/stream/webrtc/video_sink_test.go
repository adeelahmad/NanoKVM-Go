package webrtc

import (
	"testing"
	"time"
)

func TestVideoSinkFansOutWithoutBlockingAndRequestsKeyframeOnOverflow(t *testing.T) {
	m := NewWebRTCManager()
	first := make(chan VideoSample, 1)
	second := make(chan VideoSample, 2)
	m.videoSinks[1] = first
	m.videoSinks[2] = second
	now := time.Now()
	m.publishVideo(videoFrame{data: []byte{1}, capturedAt: now})
	m.publishVideo(videoFrame{data: []byte{2}, capturedAt: now})
	if m.keyframeReq != 1 {
		t.Fatal("overflow did not request a new keyframe")
	}
	if len(first) != 0 {
		t.Fatal("overflow did not clear stale frames")
	}
	if got := <-second; len(got.Data) != 1 || got.Data[0] != 1 || !got.CapturedAt.Equal(now) {
		t.Fatalf("bad sample: %+v", got)
	}
	if got := <-second; len(got.Data) != 1 || got.Data[0] != 2 {
		t.Fatalf("bad second sample: %+v", got)
	}
}
