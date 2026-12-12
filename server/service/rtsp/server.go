// Package rtsp provides an opt-in, authenticated RTSP view of the KVM stream.
package rtsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"NanoKVM-Server/common"
	"NanoKVM-Server/service/stream"
	streamwebrtc "NanoKVM-Server/service/stream/webrtc"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// Config is read from a root-owned file. RTSP credentials are independent of
// web credentials, and must be set before the listener can be enabled.
type Config struct {
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func ReadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	if cfg.Address == "" {
		cfg.Address = ":8554"
	}
	if cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("RTSP username and password are required")
	}
	return &cfg, nil
}

type Server struct {
	cfg         Config
	server      *gortsplib.Server
	out         *gortsplib.ServerStream
	video       *description.Media
	audio       *description.Media
	sink        *streamwebrtc.VideoSubscription
	audioSink   *stream.AudioSubscription
	videoFrames <-chan streamwebrtc.VideoSample
	audioFrames <-chan []byte
	done        chan struct{}
	ready       chan struct{}
	wg          sync.WaitGroup
	once        sync.Once
}

func Start(cfg Config) (*Server, error) {
	return start(cfg, nil, nil)
}

// Injected channels let tests exercise packetization without device hardware.
func start(cfg Config, videoFrames <-chan streamwebrtc.VideoSample, audioFrames <-chan []byte) (*Server, error) {
	if cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("RTSP username and password are required")
	}
	if cfg.Address == "" {
		cfg.Address = ":8554"
	}
	s := &Server{cfg: cfg, done: make(chan struct{}), ready: make(chan struct{})}
	s.server = &gortsplib.Server{Handler: s, RTSPAddress: cfg.Address}
	if err := s.server.Start(); err != nil {
		return nil, err
	}
	s.video = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}}}
	s.audio = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.Opus{PayloadTyp: 97, ChannelCount: 2}}}
	s.out = &gortsplib.ServerStream{Server: s.server, Desc: &description.Session{Medias: []*description.Media{s.video, s.audio}}}
	if err := s.out.Initialize(); err != nil {
		close(s.ready)
		s.server.Close()
		return nil, err
	}
	if videoFrames == nil {
		s.sink = streamwebrtc.SubscribeVideo()
		videoFrames = s.sink.C
	}
	if audioFrames == nil {
		s.audioSink = stream.DefaultAudioBroker().Subscribe()
		audioFrames = s.audioSink.C
	}
	s.videoFrames, s.audioFrames = videoFrames, audioFrames
	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.videoLoop() }()
	go func() { defer s.wg.Done(); s.audioLoop() }()
	close(s.ready)
	return s, nil
}

func (s *Server) Close() {
	s.once.Do(func() {
		close(s.done)
		s.wg.Wait()
		if s.sink != nil {
			s.sink.Close()
		}
		if s.audioSink != nil {
			s.audioSink.Close()
		}
		s.out.Close()
		s.server.Close()
	})
}
func (s *Server) allowed(conn *gortsplib.ServerConn, req *base.Request) bool {
	return conn.VerifyCredentials(req, s.cfg.Username, s.cfg.Password)
}
func (s *Server) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	<-s.ready
	if s.out == nil {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	if !s.allowed(ctx.Conn, ctx.Request) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	if strings.Trim(ctx.Path, "/") != "live" {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	if common.GetKvmVision().StreamType() != common.STREAM_TYPE_H264_WEBRTC {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, fmt.Errorf("RTSP requires H.264 WebRTC capture mode")
	}
	s.requestKeyframe()
	return &base.Response{StatusCode: base.StatusOK}, s.out, nil
}
func (s *Server) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	<-s.ready
	if s.out == nil {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	if !s.allowed(ctx.Conn, ctx.Request) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	if strings.Trim(ctx.Path, "/") != "live" {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	if common.GetKvmVision().StreamType() != common.STREAM_TYPE_H264_WEBRTC {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, s.out, nil
}
func (s *Server) OnPlay(_ *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	<-s.ready
	if s.out == nil || common.GetKvmVision().StreamType() != common.STREAM_TYPE_H264_WEBRTC {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil
	}
	s.requestKeyframe()
	return &base.Response{StatusCode: base.StatusOK}, nil
}
func (s *Server) requestKeyframe() {
	if s.sink != nil {
		s.sink.RequestKeyframe()
	}
}

func (s *Server) videoLoop() {
	packetizer := rtp.NewPacketizer(1200, 96, 0x1234abcd, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000)
	var last time.Time
	var sps, pps []byte
	videoFormat := s.video.Formats[0].(*format.H264)
	for {
		select {
		case <-s.done:
			return
		case frame := <-s.videoFrames:
			var nalus h264.AnnexB
			if nalus.Unmarshal(frame.Data) == nil {
				for _, nalu := range nalus {
					if len(nalu) == 0 {
						continue
					}
					switch nalu[0] & 0x1f {
					case 7:
						sps = append([]byte(nil), nalu...)
					case 8:
						pps = append([]byte(nil), nalu...)
					}
				}
				if len(sps) > 0 && len(pps) > 0 {
					videoFormat.SafeSetParams(sps, pps)
				}
			}
			elapsed := time.Duration(0)
			if !last.IsZero() {
				elapsed = frame.CapturedAt.Sub(last)
				if elapsed < 0 {
					elapsed = 0
				}
			}
			last = frame.CapturedAt
			for _, pkt := range packetizer.Packetize(frame.Data, uint32(elapsed.Seconds()*90000)) {
				_ = s.out.WritePacketRTP(s.video, pkt)
			}
		}
	}
}
func (s *Server) audioLoop() {
	packetizer := rtp.NewPacketizer(1200, 97, 0x2345abcd, &codecs.OpusPayloader{}, rtp.NewRandomSequencer(), 48000)
	for {
		select {
		case <-s.done:
			return
		case frame := <-s.audioFrames:
			for _, pkt := range packetizer.Packetize(frame, 960) {
				_ = s.out.WritePacketRTP(s.audio, pkt)
			}
		}
	}
}
