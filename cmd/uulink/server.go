package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/signaling"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

func doServe(ctx context.Context, client *api.Client, cfg *auth.Config, rules []tunnel.Rule, configPath, roomFile string, policy tunnel.SecurityPolicy, targetSessions int, official bool, onReady func()) error {
	hostname, err := cfg.EffectiveHostname()
	if err != nil {
		return fmt.Errorf("resolve hostname: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	logging.Debugf("registering controlled device %q", hostname)
	previousClientID := cfg.ClientID
	identity, err := client.InitDeviceContext(ctx, hostname)
	if err != nil {
		return fmt.Errorf("register controlled device: %w", err)
	}
	if err := updateTunnelConfig(ctx, configPath, func(saved *auth.Config) {
		if saved.ClientID == previousClientID && saved.UserID == cfg.UserID && saved.Identity().Platform == identity.Platform {
			saved.ClientID = identity.ClientID
			saved.DeviceID = identity.DeviceID
		}
	}); err != nil {
		return fmt.Errorf("save registered identity: %w", err)
	}
	if _, err := client.SetDeviceControllableContext(ctx, true); err != nil {
		return fmt.Errorf("enable controlled device: %w", err)
	}

	logging.Debugf("creating controlled room")
	room, err := client.CreateRoomContext(ctx)
	if err != nil {
		return fmt.Errorf("create room: %w", err)
	}
	var channels *peer.OfficialChannels
	if official {
		channels = peer.NewOfficialChannels(time.Duration(cfg.Network.TransportTimeoutSeconds) * time.Second)
	}
	return serveRoom(ctx, client, cfg, rules, room, roomFile, nil, guestShareOptions{}, policy, targetSessions, channels, onReady)
}

type guestShareOptions struct {
	ControlID  string
	AuthMode   api.ShareAuthMode
	CustomCode string
	// ConfigPath, when set, receives the share ID / custom code and the
	// unbound device identity so the next start reuses them.
	ConfigPath string
	// PublishURL, when set, receives the share configuration as JSON.
	PublishURL    string
	PublishSecret string
	// OnShareReady, when set, is notified once the share connect ID and code are ready.
	OnShareReady func(connectID, connectCode string)
}

func doGuestServe(ctx context.Context, client *api.Client, cfg *auth.Config, rules []tunnel.Rule, roomFile string, shareOptions guestShareOptions, policy tunnel.SecurityPolicy, targetSessions int, onReady func()) error {
	session, err := client.CreateGuestContext(ctx)
	if err != nil {
		return fmt.Errorf("create guest: %w", err)
	}
	room, err := client.CreateGuestRoomContext(ctx, session)
	if err != nil {
		return fmt.Errorf("create guest room: %w", err)
	}
	return serveRoom(ctx, client, cfg, rules, room, roomFile, session, shareOptions, policy, targetSessions, nil, onReady)
}

func doUnboundGuestServe(ctx context.Context, client *api.Client, cfg *auth.Config, rules []tunnel.Rule, roomFile string, shareOptions guestShareOptions, policy tunnel.SecurityPolicy, targetSessions int, onReady func()) error {
	hostname, err := cfg.EffectiveHostname()
	if err != nil {
		return fmt.Errorf("resolve hostname: %w", err)
	}
	session, identity, err := client.CreateUnboundGuestContext(ctx, hostname)
	if err != nil {
		return fmt.Errorf("create unbound guest: %w", err)
	}
	if err := saveUnboundIdentity(ctx, shareOptions.ConfigPath, identity); err != nil {
		return fmt.Errorf("save unbound device identity: %w", err)
	}
	logging.Debugf("unbound guest identity ready")

	room, err := client.CreateGuestRoomContext(ctx, session)
	if err != nil {
		return fmt.Errorf("create guest room: %w", err)
	}
	return serveRoom(ctx, client, cfg, rules, room, roomFile, session, shareOptions, policy, targetSessions, nil, onReady)
}

func serveRoom(ctx context.Context, client *api.Client, cfg *auth.Config, rules []tunnel.Rule, room *api.RoomConnectionInfo, roomFile string, guestSession *api.GuestSession, shareOptions guestShareOptions, policy tunnel.SecurityPolicy, targetSessions int, official *peer.OfficialChannels, onReady func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if roomFile != "" {
		roomInfoFile := roomFile
		if guestSession != nil {
			roomInfoFile = roomFile + ".room"
		}
		if err := saveRoomFile(roomInfoFile, room); err != nil {
			return fmt.Errorf("save room file: %w", err)
		}
		logging.Debugf("saved room connection info to %s", roomInfoFile)
	}

	sig, err := connectSignaling(room, false, cfg)
	if err != nil {
		return fmt.Errorf("signaling connect: %w", err)
	}
	defer sig.Close()
	if err := ctx.Err(); err != nil {
		return nil
	}

	// share is updated by the push worker and read once below, so every
	// access after the handler is installed goes through shareMu.
	var shareMu sync.Mutex
	var share *api.GuestShareInfo
	pushes := newPushQueue(sig.Done())
	if guestSession != nil {
		share, err = prepareGuestShare(ctx, client, guestSession, shareOptions)
		if err != nil {
			return err
		}
	}

	sig.On("bmsg_push", func(ev *signaling.Event) {
		if len(ev.Args) == 0 {
			return
		}

		var push struct {
			Type string `json:"type"`
			Data struct {
				ControlID string `json:"control_id"`
				Salt      string `json:"salt"`
			} `json:"data"`
		}
		if err := json.Unmarshal(ev.Args[0], &push); err != nil {
			logging.Errorf("[signaling] controlled bmsg_push parse error: %v", err)
			return
		}
		if guestSession == nil || push.Data.ControlID == "" {
			if push.Type == "remote_control" {
				logging.Warnf("remote control push has no control_id")
			} else {
				logging.Debugf("[signaling] controlled bmsg_push type=%q", push.Type)
			}
			return
		}

		// The push is answered with several API round trips; the queue keeps
		// them off the signaling read loop and in arrival order.
		if err := pushes.submit(pushQueueKey(push.Type, push.Data.ControlID), func() {
			shareMu.Lock()
			defer shareMu.Unlock()
			switch push.Type {
			case "remote_control":
				updatedShare, err := uploadGuestShareCode(ctx, client, guestSession, share, push.Data.ControlID, push.Data.Salt, shareOptions)
				if err != nil {
					logging.Errorf("upload remote-control guest share sign failed: %v", err)
					return
				}
				share = updatedShare
				if roomFile != "" {
					if err := saveGuestShareFile(roomFile, share); err != nil {
						logging.Errorf("update remote-control guest share file failed: %v", err)
					}
				}
				_, err = client.GuestShareConfirmationContext(ctx, guestSession, &api.GuestShareConfirmationRequest{
					ControlID:    push.Data.ControlID,
					AllowControl: true,
					NeedPassword: shareOptions.AuthMode != api.ShareAuthCustom,
				})
				if err != nil {
					logging.Errorf("confirm remote control failed: %v", err)
					return
				}
				logging.Infof("remote control confirmed")

			case "get_control_mode":
				logging.Debugf("get_control_mode received")
				updatedShare, err := uploadGuestShareCode(ctx, client, guestSession, share, push.Data.ControlID, push.Data.Salt, shareOptions)
				if err != nil {
					logging.Errorf("upload pushed guest share sign failed: %v", err)
					return
				}
				share = updatedShare
				controlModeRequest := api.NewGuestShareUploadControlModeRequest(push.Data.ControlID, true, shareOptions.AuthMode)
				if _, err := client.GuestShareUploadControlModeContext(ctx, guestSession, controlModeRequest); err != nil {
					logging.Errorf("upload pushed control mode failed: %v", err)
				} else {
					logging.Debugf("uploaded pushed control mode")
				}
				share.ControlID = push.Data.ControlID
				if roomFile != "" {
					if err := saveGuestShareFile(roomFile, share); err != nil {
						logging.Errorf("update guest share control_id file failed: %v", err)
					} else {
						logging.Debugf("updated guest share control_id file")
					}
				}

			default:
				logging.Debugf("[signaling] controlled bmsg_push type=%q", push.Type)
			}
		}); err != nil {
			logging.Warnf("[signaling] bmsg_push queue rejected: type=%q control_id_len=%d err=%v", push.Type, len(push.Data.ControlID), err)
		}
	})

	if guestSession != nil {
		shareMu.Lock()
		current := *share
		shareMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if roomFile != "" {
			if err := saveGuestShareFile(roomFile, &current); err != nil {
				return fmt.Errorf("save guest share file: %w", err)
			}
			logging.Debugf("saved guest share info to %s", roomFile)
		}
		if shareOptions.AuthMode == api.ShareAuthCustom {
			logging.Infof("custom assistance ready: connect_id=%s custom_code=%s", current.ConnectID, current.ConnectCode)
			logging.Infof("client command: uulink share join -id %s -code %s", current.ConnectID, current.ConnectCode)
		} else {
			logging.Infof("guest share ready: connect_id=%s connect_code=%s", current.ConnectID, current.ConnectCode)
		}
		if shareOptions.OnShareReady != nil {
			shareOptions.OnShareReady(current.ConnectID, current.ConnectCode)
		}
		// A temporary share leaves the saved fixed code available for the next start.
		fixedCode := firstNonEmpty(shareOptions.CustomCode, cfg.CustomCode)
		if shareOptions.ConfigPath != "" && (cfg.ShareID != current.ConnectID || cfg.CustomCode != fixedCode) {
			if err := updateTunnelConfig(ctx, shareOptions.ConfigPath, func(saved *auth.Config) {
				if saved.ShareID == cfg.ShareID {
					saved.ShareID = current.ConnectID
				}
				if saved.CustomCode == cfg.CustomCode {
					saved.CustomCode = fixedCode
				}
			}); err != nil {
				return fmt.Errorf("save share identity: %w", err)
			}
			cfg.ShareID = current.ConnectID
			cfg.CustomCode = fixedCode
		}
		if shareOptions.PublishURL != "" {
			if err := publishShareInfo(ctx, shareOptions.PublishURL, shareOptions.PublishSecret, &current, rules); err != nil {
				return fmt.Errorf("publish share info: %w", err)
			}
		}
	}

	expandSet := newSessionSet(ctx, cfg.Network.BondTCP && official == nil)
	defer expandSet.closeAll()
	p, err := peer.NewControlled(&peer.Config{
		Bond:        expandSet.bond,
		Official:    official,
		VersionName: cfg.Identity().VersionName,
		Platform:    cfg.Identity().Platform,
		Network:     cfg.Network,
		Signal:      sig,
	})
	if err != nil {
		return fmt.Errorf("create controlled peer: %w", err)
	}
	defer p.Close()

	// The controller drives pool growth: it is the side that can tell whether
	// the connection landed on a relay. Each extra session needs a room of its
	// own, which this side mints on request.
	pool := tunnel.NewSessionPool(targetSessions, nil)
	tun, err := tunnel.NewTunnelWithSettings(rules, pool, cfg.Network)
	if err != nil {
		return err
	}
	tun.SetSecurityPolicy(policy)
	if expandSet.bond != nil {
		tun.UseBond(expandSet.bond)
	}
	defer attachTelemetry(ctx, p, pool, tun)()
	tun.AddSession("primary", p)
	p.OnModeChange(pool.OnModeDetected)

	if official != nil {
		official.OnFrame(tun.UseOfficialMapping(official.SendFrame, false))
	} else {
		maxExtra := max(0, min(targetSessions, cfg.Network.SessionLimit)-1)
		mint := newExpansionMinter(cfg, tun, pool, expandSet, maxExtra, shareOptions, policy)
		expandSet.bindControl = func(path *peer.Peer) {
			path.OnControlMessage(serveExpandRequests(path, maxExtra, tun.MinSessions(), mint))
		}
		expandSet.bindControl(p)
	}
	runErr := make(chan error, 1)
	monitorPrimary(expandSet.ctx, p, runErr)
	ready := make(chan struct{})
	p.OnControlOpen(func() {
		if len(rules) > 0 {
			if err := tun.Start(); err != nil {
				select {
				case runErr <- fmt.Errorf("start tunnel: %w", err):
				default:
				}
				return
			}
			logActiveMappings("reverse port forwarding active", rules)
		} else {
			logging.Infof("inbound port mapping active (no reverse mappings configured)")
		}
		logSecurityPolicy(policy)
		close(ready)
	})
	defer tun.Stop()

	if room.ReportURL != "" && room.ReportToken != "" {
		reportCtx, cancelReports := context.WithCancel(ctx)
		var reports sync.WaitGroup
		reports.Go(func() {
			started := time.Now()
			if _, err := client.ReportIPContext(reportCtx, room); err != nil {
				logging.Debugf("report relay IP: %v", err)
			}
			if _, err := client.ReportEchoServersContext(reportCtx, room); err != nil {
				logging.Debugf("report relay echo servers: %v", err)
			}
			logging.Infof("[startup] stage=relay_reports duration_ms=%d", time.Since(started).Milliseconds())
		})
		defer func() {
			cancelReports()
			reports.Wait()
		}()
	}

	nsDisc := sig.NamespaceDisconnected()
	primaryLost := func(cause error) error {
		if ready != nil {
			return cause
		}
		return survivePrimaryLoss(ctx, pool, func() {
			_ = p.Close()
			_ = sig.Close()
		}, cause)
	}
	for {
		select {
		case <-ready:
			ready = nil
			onReady()
		case <-ctx.Done():
			logging.Infof("interrupted, shutting down")
			return nil
		case <-sig.Done():
			return primaryLost(errSignalingClosed)
		case <-nsDisc:
			nsDisc = nil
			if p.ConnectionState() != "connected" {
				logging.Warnf("[signaling] namespace disconnected before peer connected; refreshing room")
				return primaryLost(errSignalingClosed)
			}
			logging.Infof("[signaling] namespace disconnected while peer active; keeping peer connection")
		case err := <-runErr:
			return primaryLost(err)
		}
	}
}

func prepareGuestShare(ctx context.Context, client *api.Client, session *api.GuestSession, options guestShareOptions) (*api.GuestShareInfo, error) {
	if _, err := client.GuestSetDeviceControllableContext(ctx, session, true); err != nil {
		return nil, fmt.Errorf("set guest device controllable: %w", err)
	}
	share, err := waitForGuestConnectID(ctx, client, session)
	if err != nil {
		return nil, fmt.Errorf("get guest share info: %w", err)
	}
	share, err = ensureGuestShareCode(ctx, client, session, share, options)
	if err != nil {
		return nil, fmt.Errorf("prepare guest share code: %w", err)
	}
	controlID := firstNonEmpty(options.ControlID, share.ConnectID)
	request := api.NewGuestShareUploadControlModeRequest(controlID, true, options.AuthMode)
	if _, err := client.GuestShareUploadControlModeContext(ctx, session, request); err != nil {
		return nil, fmt.Errorf("upload guest control mode: %w", err)
	}
	return share, nil
}

func waitForGuestConnectID(ctx context.Context, client *api.Client, session *api.GuestSession) (*api.GuestShareInfo, error) {
	var lastErr error
	for attempt := range 5 {
		if attempt > 0 && !waitRecovery(ctx, time.Second) {
			return nil, ctx.Err()
		}
		share, err := client.GetGuestShareInfoContext(ctx, session)
		if err == nil && share.ConnectID != "" {
			return share, nil
		} else if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("connect_id is empty")
		}
	}
	return nil, lastErr
}

func ensureGuestShareCode(ctx context.Context, client *api.Client, session *api.GuestSession, share *api.GuestShareInfo, shareOptions guestShareOptions) (*api.GuestShareInfo, error) {
	controlID := share.ConnectID
	if shareOptions.ControlID != "" {
		controlID = shareOptions.ControlID
	}
	temporaryCode := share.ConnectCode
	if temporaryCode == "" {
		var err error
		temporaryCode, err = api.GenerateSharePassCode()
		if err != nil {
			return nil, err
		}
	}
	customCode := shareOptions.CustomCode
	if customCode == "" && shareOptions.AuthMode != api.ShareAuthTemporary {
		var err error
		customCode, err = api.GenerateCustomShareCode()
		if err != nil {
			return nil, err
		}
	}
	request := api.NewGuestShareUploadSignRequest(controlID, temporaryCode, customCode, shareOptions.AuthMode)
	if _, err := client.GuestShareUploadSignContext(ctx, session, request); err != nil {
		return nil, err
	}
	uploadedCode := temporaryCode

	refreshed, err := client.GetGuestShareInfoContext(ctx, session)
	if err != nil {
		return nil, fmt.Errorf("refresh after upload sign: %w", err)
	}
	if refreshed.ConnectID != "" && refreshed.ConnectID != share.ConnectID {
		return nil, fmt.Errorf("connect_id changed after upload sign")
	}
	if refreshed.ConnectCode != "" {
		temporaryCode = refreshed.ConnectCode
	}
	logging.Debugf("guest share code refresh: uploaded_len=%d returned_len=%d changed=%v",
		len(uploadedCode), len(refreshed.ConnectCode), refreshed.ConnectCode != uploadedCode)
	refreshed.ConnectID = share.ConnectID
	refreshed.TemporaryCode = temporaryCode
	refreshed.CustomCode = customCode
	refreshed.ConnectCode = api.ShareJoinCode(temporaryCode, customCode, shareOptions.AuthMode)
	if shareOptions.ControlID != "" {
		refreshed.ControlID = shareOptions.ControlID
	}
	return refreshed, nil
}

func uploadGuestShareCode(ctx context.Context, client *api.Client, session *api.GuestSession, share *api.GuestShareInfo, controlID, salt string, shareOptions guestShareOptions) (*api.GuestShareInfo, error) {
	temporaryCode := share.TemporaryCode
	if temporaryCode == "" && shareOptions.AuthMode != api.ShareAuthCustom {
		temporaryCode = share.ConnectCode
	}
	if temporaryCode == "" {
		var err error
		temporaryCode, err = api.GenerateSharePassCode()
		if err != nil {
			return nil, err
		}
	}
	customCode := share.CustomCode
	if customCode == "" && shareOptions.AuthMode != api.ShareAuthTemporary {
		var err error
		customCode, err = api.GenerateCustomShareCode()
		if err != nil {
			return nil, err
		}
	}
	var request *api.GuestShareUploadSignRequest
	if salt != "" {
		request = api.NewGuestShareUploadSignRequestWithSalt(controlID, salt, temporaryCode, customCode, shareOptions.AuthMode)
		logging.Debugf("uploading salted guest share sign: control_id_len=%d salt_len=%d", len(controlID), len(salt))
	} else {
		request = api.NewGuestShareUploadSignRequest(controlID, temporaryCode, customCode, shareOptions.AuthMode)
	}
	if _, err := client.GuestShareUploadSignContext(ctx, session, request); err != nil {
		return nil, err
	}
	uploadedCode := temporaryCode
	refreshed, err := client.GetGuestShareInfoContext(ctx, session)
	if err != nil {
		return nil, fmt.Errorf("refresh after pushed upload sign: %w", err)
	}
	if refreshed.ConnectID != "" && refreshed.ConnectID != share.ConnectID {
		return nil, fmt.Errorf("connect_id changed after pushed upload sign")
	}
	if refreshed.ConnectCode != "" {
		temporaryCode = refreshed.ConnectCode
	}
	logging.Debugf("pushed guest share code refresh: uploaded_len=%d returned_len=%d changed=%v",
		len(uploadedCode), len(refreshed.ConnectCode), refreshed.ConnectCode != uploadedCode)
	refreshed.ConnectID = share.ConnectID
	refreshed.TemporaryCode = temporaryCode
	refreshed.CustomCode = customCode
	refreshed.ConnectCode = api.ShareJoinCode(temporaryCode, customCode, shareOptions.AuthMode)
	refreshed.ControlID = controlID
	return refreshed, nil
}

type roomFileInfo struct {
	SignalingServer string   `json:"signaling_server"`
	SignalingList   []string `json:"signaling_list"`
	Token           string   `json:"token"`
}

type guestShareFileInfo struct {
	ConnectID     string `json:"connect_id"`
	ConnectCode   string `json:"connect_code"`
	TemporaryCode string `json:"temporary_code,omitempty"`
	CustomCode    string `json:"custom_code,omitempty"`
	ControlID     string `json:"control_id,omitempty"`
}

func saveGuestShareFile(path string, share *api.GuestShareInfo) error {
	return auth.SaveJSONFile(path, guestShareFileInfo{
		ConnectID:     share.ConnectID,
		ConnectCode:   share.ConnectCode,
		TemporaryCode: share.TemporaryCode,
		CustomCode:    share.CustomCode,
		ControlID:     share.ControlID,
	})
}

func saveRoomFile(path string, room *api.RoomConnectionInfo) error {
	return auth.SaveJSONFile(path, roomFileInfo{
		SignalingServer: room.SignalingServer,
		SignalingList:   room.SignalingList,
		Token:           room.Token,
	})
}

func loadRoomFile(path string) (*api.RoomConnectionInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info roomFileInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, err
	}
	if info.Token == "" || (info.SignalingServer == "" && len(info.SignalingList) == 0) {
		return nil, fmt.Errorf("room file has no signaling token or gateway")
	}
	return &api.RoomConnectionInfo{
		SignalingServer: info.SignalingServer,
		SignalingList:   info.SignalingList,
		Token:           info.Token,
	}, nil
}
