// SPDX-License-Identifier: GPL-2.0
//TermBuzz
// Copyright (C) 2026  Lalit Hinduja

//    This program is free software; you can redistribute it and/or modify
//    it under the terms of the GNU General Public License as published by
//    the Free Software Foundation;

//    This program is distributed in the hope that it will be useful,
//    but WITHOUT ANY WARRANTY; without even the implied warranty of
//    MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
//    GNU General Public License for more details.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"runtime"

	"log"
	"os"

	"github.com/LH-10/TermBuzz/shared/constants"
	"github.com/LH-10/TermBuzz/shared/models"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/interceptor"
	"github.com/pion/mediadevices"
	"github.com/pion/mediadevices/pkg/codec/opus"
	_ "github.com/pion/mediadevices/pkg/driver/microphone"
	"github.com/pion/webrtc/v4"
)

type connector struct {
	setNil    chan struct{}
	peerConn  *webrtc.PeerConnection
	signaling messaging
}

func (c *connector) GetWebSocketConn() *websocket.Conn {
	return c.signaling.conn
}
func (c *connector) ReleasePeerConnection() {
	<-c.setNil
	c.peerConn = nil
	fmt.Print("PeerConnection released")
}

func GetAudio(codecSelector *mediadevices.CodecSelector) ([]mediadevices.Track, error) {
	stream, err := mediadevices.GetUserMedia(mediadevices.MediaStreamConstraints{
		Audio: func(mtc *mediadevices.MediaTrackConstraints) {
			// mtc.AudioConstraints=prop.AudioConstraints{}
		},
		Codec: codecSelector,
	})
	if err != nil {
		return nil, err
	}

	audioTrack := stream.GetAudioTracks()
	return audioTrack, nil
}

func RegisterPeerConnEvents(peerConn *webrtc.PeerConnection) {
	peerConn.OnICEConnectionStateChange(func(is webrtc.ICEConnectionState) { fmt.Print("IceConnection State:", is.String()) })
	peerConn.OnICEGatheringStateChange(func(is webrtc.ICEGatheringState) {
		fmt.Print("Ice Gethering state:", is, "\n\n")
	})

	peerConn.OnTrack(handle_tracks)
}

// creates peerconn with codecs and registers events  such as onTrack
func CreatePeerConn(release chan struct{}) (*webrtc.PeerConnection, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		panic(err)
	}
	opusParams, err := opus.NewParams()
	opusParams.RTPCodec().ClockRate = 48000
	opusParams.RTPCodec().Channels = 0
	if err != nil {
		fmt.Println("opus err")
		panic(err)
	}
	codecSelector := mediadevices.NewCodecSelector(mediadevices.WithAudioEncoders(&opusParams))
	codecSelector.Populate(m)
	i := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, i); err != nil {
		panic(err)
	}
	var config webrtc.Configuration
	config.ICEServers = []webrtc.ICEServer{{URLs: clientConfig.STUNServers}}

	peerConn, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i)).NewPeerConnection(config)
	if err != nil {
		log.Println(err)
		return nil, err
	}
	audioTrack, err := GetAudio(codecSelector)
	if err != nil {
		return nil, err
	}
	for _, track := range audioTrack {

		peerConn.AddTrack((track))
	}
	peerConn.OnConnectionStateChange(func(pcs webrtc.PeerConnectionState) {
		if peerConn.ConnectionState() == webrtc.PeerConnectionStateClosed {
			release <- struct{}{}
			fmt.Println("Sents Message to release")
		}
		if peerConn.ConnectionState() == webrtc.PeerConnectionStateDisconnected {
			for _, sender := range peerConn.GetSenders() {
				peerConn.RemoveTrack(sender)
			}
			err := audioTrack[0].Close() //release audio device
			if err != nil {
				fmt.Println("Error: ", err)
				return
			}
			err = peerConn.Close()
			if err != nil {
				fmt.Println("Error: ", err)
				return
			}
			fmt.Println("Cleanup")
		}
		fmt.Print("webrtc Connection", pcs, "\n")
	})
	RegisterPeerConnEvents(peerConn)
	return peerConn, nil
}

func handleMessage(myConn *connector, messageToServer *models.ClientMessageFormatFut, inps *bufio.Scanner) {
	switch messageToServer.Payload.Message {
	case "help":
		fmt.Printf("command:\n\t%s\n\t%s\n\t%s\n", "list", "msg", "connect")
		messageToServer.Payload.Message = ""
	case "list":
		messageToServer.MessageType = constants.RequestPeerList
	case "msg":
		messageToServer.MessageType = constants.PeerChat
		clientName := ""
		inps.Scan()
		clientName = inps.Text()
		messageToServer.RecieverName = clientName
		fmt.Print("Enter Message:")
		inps.Scan()
		messageToServer.Payload.Message = inps.Text()
	case "connect":
		inps.Scan()
		recvr := inps.Text()
		fmt.Println("making call")
		MakeCall(myConn, recvr)
		fmt.Println("made call")
	default:
		fmt.Println("Invlaid choice")

	}

}

// initiate sdp exchange
func MakeCall(myConn *connector, reciever string) error {
	if myConn.peerConn == nil {
		var err error
		fmt.Println("here  make call ")

		myConn.setNil = make(chan struct{})
		myConn.peerConn, err = CreatePeerConn(myConn.setNil)
		if err != nil {
			fmt.Println("error")
			return err
		}
		go myConn.ReleasePeerConnection()
	}
	myConn.peerConn.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i == nil {
			fmt.Println("caller has nil candidate")
			return
		}
		fmt.Println("on ice candidte fired")
		candidate := i.ToJSON()
		myConn.signaling.send(models.ClientMessageFormatFut{
			RecieverName: reciever,
			MessageType:  constants.Candidate, //candidtae type new
			Payload: struct {
				Message string "json:\"message\""
				*webrtc.SessionDescription
				*webrtc.ICECandidateInit
			}{
				Message:          i.String(),
				ICECandidateInit: &candidate,
			},
		})
	})
	sdp, err := myConn.peerConn.CreateOffer(&webrtc.OfferOptions{})
	if err != nil {
		fmt.Println(err)
		return err
	}

	err = myConn.peerConn.SetLocalDescription(sdp)
	if err != nil {
		return err
	}
	myConn.signaling.send(models.ClientMessageFormatFut{

		RecieverName: reciever,
		MessageType:  constants.SDPExchange,
		Payload: struct {
			Message string `json:"message"`
			*webrtc.SessionDescription
			*webrtc.ICECandidateInit
		}{
			Message:            "SDP",
			SessionDescription: &sdp,
			ICECandidateInit:   nil,
		},
	})
	return nil
}

// read remote sdp and generate answer
func IncomingCall(reciever string, myConn *connector, remoteSDP *webrtc.SessionDescription) (webrtc.SessionDescription, error) {
	var err error
	if myConn.peerConn == nil {
		fmt.Println("here incoming")
		myConn.setNil = make(chan struct{})
		myConn.peerConn, err = CreatePeerConn(myConn.setNil)
		if err != nil {
			fmt.Println("error")
			fmt.Println("error while creating peerconn obj")
			return webrtc.SessionDescription{}, err
		}
		go myConn.ReleasePeerConnection()
	}
	myConn.peerConn.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i == nil {
			fmt.Println("nil  candidate object")
			return
		}
		fmt.Println("on ice candidte fired")
		candidate := i.ToJSON()
		myConn.signaling.send(models.ClientMessageFormatFut{
			RecieverName: reciever,
			MessageType:  constants.Candidate, //candidtae type new
			Payload: struct {
				Message string "json:\"message\""
				*webrtc.SessionDescription
				*webrtc.ICECandidateInit
			}{
				Message:          i.String(),
				ICECandidateInit: &candidate,
			},
		})
	})
	fmt.Println("sdp from remote peer :", *remoteSDP, "\n\n ")
	myConn.peerConn.SetRemoteDescription(*remoteSDP)
	ansSDP, err := myConn.peerConn.CreateAnswer(nil)
	if err != nil {
		fmt.Println(err)
		return webrtc.SessionDescription{}, err
	}
	fmt.Println("created ansSPD:", ansSDP)
	err = myConn.peerConn.SetLocalDescription(ansSDP)
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	fmt.Println("here")
	return ansSDP, nil
}

func ReadAnswer(peerConn *webrtc.PeerConnection, remoteSDP webrtc.SessionDescription) error {
	err := peerConn.SetRemoteDescription(remoteSDP)
	return err
}

type messaging struct {
	conn *websocket.Conn
	ctx  context.Context
}

func (msg *messaging) send(message models.ClientMessageFormatFut) {

	binMsg, err := SerializeMessage(message)

	if err != nil {
		panic(fmt.Sprintf("Error during serialize %v", err))

	}
	msg.conn.Write(msg.ctx, websocket.MessageBinary, binMsg)
}

func (msg *messaging) read() {

}

var clientConfig ClientConfig

func main() {
	var err error
	configFilePath := flag.String("config", "./client.config", "path for the config file , it contains connections string  ")
	flag.Parse()
	fmt.Println("config file:", *configFilePath)
	clientConfig, err = ReadConfig(*configFilePath)
	if err != nil {
		fmt.Println("Error:", err, "Error while reading config , \nmake sure ", *configFilePath, "exists")
		return
	}
	// var peerConn *webrtc.PeerConnection
	// peerConn, err = createPeerConn()
	// if err != nil {
	// 	log.Println(err)
	// }

	myConn := connector{}
	var messageToServer models.ClientMessageFormatFut
	messageToServer.SenderName = clientConfig.UserName
	// msgr := messaging{}
	myConn.signaling = messaging{ctx: context.Background()}
	// ipadd := flag.String("ip", "192.168.1.5", "ipaddress of server")
	port := clientConfig.SignalingServerPort
	var address string
	if port == 0 {

		address = fmt.Sprintf("ws://%s", clientConfig.SignalingServerURL)
	} else {
		address = fmt.Sprintf("ws://%s:%d", clientConfig.SignalingServerURL, port)
	}
	myConn.signaling.conn, _, err = websocket.Dial(myConn.signaling.ctx, address, nil)
	if err != nil {
		log.Println(err)
	}
	defer myConn.GetWebSocketConn().CloseNow()
	var v models.ServerMessage

	fmt.Println("Enter 1 to request cleint ID any other key to skip")
	var choice int
	fmt.Scan(&choice)

	if choice == 1 {
		fmt.Println("requesting Client id.....")
		messageToServer.MessageType = constants.RequestID
		messageToServer.Payload.Message = "REq"
		fmt.Println(messageToServer)
		tempbt, err := json.Marshal(messageToServer)
		if err != nil {
			fmt.Println(err)
		}
		err = json.Unmarshal(tempbt, &messageToServer)
		if err != nil {
			fmt.Println("err:", err, err.Error())
			fmt.Println("here")
		}

		err = wsjson.Write(myConn.signaling.ctx, myConn.GetWebSocketConn(), messageToServer)
		if err != nil {
			fmt.Println("err:", err)
			return
		}
		fmt.Println("Waiting for id......")
		for {
			err = wsjson.Read(myConn.signaling.ctx, myConn.GetWebSocketConn(), &v)
			if err != nil {
				fmt.Println("Error:", err)
				runtime.Goexit()
			}
			fmt.Println(v)
			if v.MessageType == constants.ClientIDResponse {
				messageToServer.ClientId = v.ClientId
				fmt.Println("Id recieved.")
				break
			}

		}
		fmt.Println(messageToServer.SenderName, " ", messageToServer.ClientId)
	}

	messageToServer.MessageType = constants.Blank
	inps := bufio.NewScanner(os.Stdin)
	// menu := v.Message
	var message_receiver models.ClientMessageFormatFut
	go func() {
		for {
			err = wsjson.Read(myConn.signaling.ctx, myConn.GetWebSocketConn(), &message_receiver)
			if err != nil {
				fmt.Println(err.Error(), err)
				if myConn.GetWebSocketConn().Ping(myConn.signaling.ctx) != nil {
					fmt.Println("Cannot connect")
					runtime.Goexit()
				}
			}
			fmt.Println("Message of type", message_receiver.MessageType)
			fmt.Println(message_receiver.Payload.Message, "\t\n\n", message_receiver)
			switch message_receiver.MessageType {
			case constants.SDPExchange: //someone sent sdp to connect
				fmt.Println("SDP Exchange initiated")
				ans, err := IncomingCall(message_receiver.SenderName, &myConn, message_receiver.Payload.SessionDescription)
				if err != nil {
					fmt.Println(err)
					continue
				}
				messageToServer.RecieverName = message_receiver.SenderName
				messageToServer.SenderName = message_receiver.RecieverName
				messageToServer.MessageType = constants.SDPAnswer
				messageToServer.Payload.Message = "SDPAnswer"
				messageToServer.Payload.SessionDescription = &ans
				myConn.signaling.send(messageToServer)
				fmt.Println("SDP answer sent")
			case constants.SDPAnswer: // got sdp answer as response from peer
				fmt.Println("Got an answer")
				err := ReadAnswer(myConn.peerConn, *message_receiver.Payload.SessionDescription)
				if err != nil {
					fmt.Println(err)
					continue
				}
				fmt.Println("Got an answer", *myConn.peerConn.CurrentRemoteDescription() == *message_receiver.Payload.SessionDescription)
			case constants.PeerChat:
				fmt.Println("PeerChat")
				fmt.Println(message_receiver)
			case constants.Candidate:
				fmt.Print("in ice candidates")
				if message_receiver.Payload.ICECandidateInit == nil {
					fmt.Println(errors.New("Empty candidate in Paylod"))
				}
				fmt.Println("all set adding candidates")
				err := myConn.peerConn.AddICECandidate(*message_receiver.Payload.ICECandidateInit)
				if err != nil {
					log.Println(err)
				} else {
					fmt.Println("Added ", *message_receiver.Payload.ICECandidateInit, " :CANDIDATE\n ")
				}
			}
		}
	}()
	inps.Split(bufio.ScanWords)
	fmt.Printf("TermBuzz> ")
	for inps.Scan() {
		messageToServer.Payload.Message = inps.Text()

		if messageToServer.Payload.Message == "exit" {
			fmt.Println("Exiting")
			break
		}

		handleMessage(&myConn, &messageToServer, inps)

		if messageToServer.Payload.Message != "" {
			err = wsjson.Write(myConn.signaling.ctx, myConn.GetWebSocketConn(), messageToServer)
			messageToServer.Payload.Message = ""
			messageToServer.MessageType = constants.Blank
		}

		// log.Println(v)
		if err != nil {
			log.Println(err)
			if myConn.GetWebSocketConn().Ping(myConn.signaling.ctx) != nil {
				log.Println("Cannot connect")
				myConn.GetWebSocketConn().CloseNow()
				runtime.Goexit()
			}
		}

		fmt.Printf("TermBuzz> ")
	}

	myConn.GetWebSocketConn().Close(websocket.StatusNormalClosure, "closed")
}
