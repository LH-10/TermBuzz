package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/ebitengine/oto/v3"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/jitterbuffer"
	opuslib "github.com/pion/opus"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

var globalAudioCtx *oto.Context = nil

type AudioController struct {
	ctx    *oto.Context
	Player *oto.Player
	ready  chan struct{}
}

func (ac *AudioController) StopAudio() error {
	return ac.ctx.Suspend()
}
func (ac *AudioController) AssignReader(r io.Reader) {
	ac.Player = ac.ctx.NewPlayer(r)
}

func (ac *AudioController) IsPlayerNil() bool {
	return ac.Player == nil
}

func (ac *AudioController) Initialize() error {
	if globalAudioCtx != nil {
		ac.ctx = globalAudioCtx
		ac.ctx.Resume()
		return ac.ctx.Err()
	}

	options := oto.NewContextOptions{SampleRate: 48000, Format: oto.FormatSignedInt16LE, ChannelCount: 2}
	var err error
	globalAudioCtx, ac.ready, err = oto.NewContext(&options)
	if err != nil {
		fmt.Println("Error", err)
		return err
	}
	ac.ctx = globalAudioCtx
	<-ac.ready
	if err := ac.ctx.Err(); err != nil {
		return err
	}
	return nil
}
func streamReader(t *webrtc.TrackRemote, rtpreader interceptor.RTPReader) {
	var depacktizer rtp.Depacketizer
	switch t.Codec().MimeType {
	case webrtc.MimeTypeOpus:
		depacktizer = &codecs.OpusPacket{}
		_ = depacktizer //was using with sample builder but since i removed sample builder this might not be needed
		fmt.Println("Opus Code")
	default:
		fmt.Println("invalid codec")
		return
	}
	audio_c := AudioController{}
	// sb := samplebuilder.New(90, depacktizer, t.Codec().ClockRate)
	opusdecoder, err := opuslib.NewDecoderWithOutput(48000, 2)
	if err != nil {
		fmt.Println(err)
		return
	}

	rdr := &opusCodecReader{opusDecoder: opusdecoder}
	go rdr.Init()
	err = audio_c.Initialize()

	if err != nil {
		fmt.Println(err)
		return
	}
	audio_c.AssignReader(rdr)
	rtp_read_stop := make(chan error)
	go func() {
		bpacket := [1024]byte{}
		packet := rtp.Packet{}

		for {

			n, _, err := rtpreader.Read(bpacket[:1024], nil)

			if err != nil {
				fmt.Println(err)
				if errors.Is(err, jitterbuffer.ErrPopWhileBuffering) {
					time.Sleep(4 * time.Millisecond)
					continue
				}
				if errors.Is(err, jitterbuffer.ErrNotFound) {
					time.Sleep(2 * time.Millisecond)
					continue
				}

				rtp_read_stop <- err
				return
			}
			// packet, _, err := t.ReadRTP()
			if err := packet.Unmarshal(bpacket[:n]); err != nil {
				log.Println(err)
				continue
			}
			_, err = rdr.Write(packet.Payload)
			if err != nil {
				log.Println(err)
				continue
			}
			// sb.Push(packet)

			// for sample := sb.Pop(); sample != nil; sample = sb.Pop() {
			// 	_, err := rdr.Write(sample.Data)

			// 	if err != nil {
			// 		fmt.Println(err)
			// 	}
			// }

		}
	}()
	for {
		if !audio_c.Player.IsPlaying() {

			if rdr.HasData() {
				go audio_c.Player.Play()
				break
			}
		}
	}
	fmt.Println("playing now")
	fmt.Println("IS null:", audio_c.IsPlayerNil())
	for {
		fmt.Println("rtp error", <-rtp_read_stop)
		rdr.stopReading = true
		audio_c.Player.Pause()
		audio_c.Player = nil
		rdr = nil
		break
	}
	err = audio_c.StopAudio()
	if err != nil {
		fmt.Println("Error while trying to suspend audio", err)
	}
}

func handle_tracks(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
	fmt.Println("codec:", t.Codec())

	reciverOption := jitterbuffer.WithBufferOptions(
		jitterbuffer.WithMinimumPacketCount(25),
		jitterbuffer.WithDynamicLength(jitterbuffer.DynamicLengthConfig{
			MinPackets: 20, MaxPackets: 100,
			StepPackets: 4, UnderflowsPerMinute: 3},
		),
		jitterbuffer.WithTargetDuration(time.Millisecond*20),
	)

	factory, err := jitterbuffer.NewInterceptor(reciverOption)
	if err != nil {
		log.Println(err)
		return
	}
	gen, err := factory.NewInterceptor("")
	if err != nil {
		log.Println(err)
		return
	}

	chain := interceptor.NewChain([]interceptor.Interceptor{gen})
	rtpreader := chain.BindRemoteStream(&interceptor.StreamInfo{SSRC: uint32(t.SSRC()), ClockRate: 48000}, interceptor.RTPReaderFunc(
		func(b []byte, _ interceptor.Attributes) (int, interceptor.Attributes, error) {
			t.SetReadDeadline(time.Now().Add(10 * time.Second))

			n, a, err := t.Read(b)
			if err != nil {
				go fmt.Println(err)
				return 0, nil, err
			}
			return n, a, nil
		},
	))
	rtcpWriter := chain.BindRTCPWriter(interceptor.RTCPWriterFunc(func(pkts []rtcp.Packet, attributes interceptor.Attributes) (int, error) {
		return r.Transport().WriteRTCP(pkts)
	}))
	_ = rtcpWriter
	fmt.Print("recieving tracks")
	fmt.Print("Paylaod tpe", t.PayloadType())
	streamReader(t, rtpreader)

}
