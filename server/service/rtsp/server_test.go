//go:build !linux || !cgo

package rtsp

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"NanoKVM-Server/common"
	streamwebrtc "NanoKVM-Server/service/stream/webrtc"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

func TestConfigRequiresCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rtsp.json")
	if cfg, err := ReadConfig(path); err != nil || cfg != nil {
		t.Fatalf("missing config: %v %v", cfg, err)
	}
	if err := os.WriteFile(path, []byte(`{"address":":8554"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(path); err == nil {
		t.Fatal("accepted missing credentials")
	}
	if err := os.WriteFile(path, []byte(`{"username":"viewer","password":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ReadConfig(path)
	if err != nil || cfg.Address != ":8554" {
		t.Fatalf("invalid config: %+v %v", cfg, err)
	}
}

func TestAuthenticatedStreamCarriesBothTracks(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	videoFrames := make(chan streamwebrtc.VideoSample, 1)
	audioFrames := make(chan []byte, 1)
	s, err := start(Config{Address: addr, Username: "viewer", Password: "test-secret"}, videoFrames, audioFrames)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	badURL, _ := base.ParseURL(fmt.Sprintf("rtsp://viewer:wrong@%s/live", addr))
	bad := &gortsplib.Client{Scheme: badURL.Scheme, Host: badURL.Host}
	if err := bad.Start(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bad.Describe(badURL); err == nil {
		bad.Close()
		t.Fatal("wrong password accepted")
	}
	bad.Close()

	u, _ := base.ParseURL(fmt.Sprintf("rtsp://viewer:test-secret@%s/live", addr))
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatal(err)
	}
	if len(desc.Medias) != 2 {
		t.Fatalf("got %d tracks", len(desc.Medias))
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	received := make(chan description.MediaType, 8)
	c.OnPacketRTPAny(func(m *description.Media, _ format.Format, _ *rtp.Packet) { received <- m.Type })
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	videoFrames <- streamwebrtc.VideoSample{Data: []byte{0, 0, 0, 1, 0x65, 0x01}, CapturedAt: time.Now()}
	audioFrames <- []byte{0xf8, 0xff, 0xfe}

	seen := map[description.MediaType]bool{}
	deadline := time.After(4 * time.Second)
	for len(seen) < 2 {
		select {
		case typ := <-received:
			seen[typ] = true
		case <-deadline:
			t.Fatalf("received tracks: %v", seen)
		}
	}
	vision := common.GetKvmVision()
	vision.SetStreamType(common.STREAM_TYPE_H265_DIRECT)
	defer vision.SetStreamType(common.STREAM_TYPE_H264_WEBRTC)
	other := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, _, err := other.Describe(u); err == nil {
		t.Fatal("accepted an incompatible video mode")
	}

}
