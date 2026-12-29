package remote

import (
	"context"
	"strings"

	"github.com/wanyakun/hive/internal/driver"
)

// Compile-time check that RemotePeerDriver satisfies driver.Driver seamlessly.
var _ driver.Driver = (*RemotePeerDriver)(nil)

// RemotePeerDriver wraps a paired remote hived node as a standard driver.Driver,
// allowing the local Scheduler to dispatch any member's headless turns to a remote machine
// with real-time event streaming and cancellation propagation.
type RemotePeerDriver struct {
	Peer          PeerConfig
	DriverName    string
	CallbackURL   string
	CallbackToken string
	Client        *Client
}

// NewRemotePeerDriver creates a driver.Driver dispatching turns to peer using driverName.
func NewRemotePeerDriver(peer PeerConfig, driverName string) *RemotePeerDriver {
	return &RemotePeerDriver{
		Peer:       peer,
		DriverName: strings.TrimSpace(driverName),
		Client:     NewClient(peer),
	}
}

func (d *RemotePeerDriver) Name() string {
	drv := strings.TrimSpace(d.DriverName)
	if drv == "" {
		drv = "remote"
	}
	if name := strings.TrimSpace(d.Peer.Name); name != "" {
		return "remote:" + name + "/" + drv
	}
	return "remote/" + drv
}

func (d *RemotePeerDriver) RunTurn(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
	cli := d.Client
	if cli == nil {
		cli = NewClient(d.Peer)
	}
	drvName := strings.TrimSpace(d.DriverName)
	if drvName == "" {
		drvName = strings.TrimSpace(req.Member.Driver)
	}
	workDir := strings.TrimSpace(d.Peer.DefaultWorkDir)
	if workDir == "" {
		workDir = strings.TrimSpace(req.WorkDir)
	}

	remoteReq := RemoteTurnRequest{
		Driver:        drvName,
		Model:         req.Member.Model,
		WorkDir:       workDir,
		Prompt:        req.Prompt,
		SessionID:     req.SessionID,
		SessionName:   req.SessionName,
		RepoRoot:      req.RepoRoot,
		TurnID:        req.TurnID,
		Member:        req.Member,
		CallbackURL:   d.CallbackURL,
		CallbackToken: d.CallbackToken,
	}
	return cli.RunTurnStream(ctx, remoteReq, hooks)
}
