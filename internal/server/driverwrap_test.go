package server

import (
	"context"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The dialog and guard logic moved into internal/driver (H3); these keep
// the names the server's tests use for it.

// screenAnswerer answers through a bare screen, as the herdr driver does.
type screenAnswerer struct{ io paneIO }

func (s screenAnswerer) CheckAnswer(action string) error {
	return driver.NewHerdr(nil).CheckAnswer(action)
}

func (s screenAnswerer) Dialog(ctx context.Context, a herdr.AgentInfo, req driver.DialogRequest) (*dialog.Dialog, error) {
	return driver.ScreenDialog(ctx, s.io, a, req.Ask)
}

func (s screenAnswerer) Answer(ctx context.Context, a herdr.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error) {
	return driver.ScreenAnswer(ctx, s.io, a, d, action, index)
}

func answerDialog(ctx context.Context, io paneIO, agent herdr.AgentInfo, ask *transcript.Ask, body answerBody, dd *answerDedupe, now time.Time) (int, any) {
	return answerWith(ctx, screenAnswerer{io}, agent, ask, body, dd, now)
}

func currentDialog(ctx context.Context, io paneIO, agent herdr.AgentInfo, ask *transcript.Ask) (*dialog.Dialog, error) {
	return driver.ScreenDialog(ctx, io, agent, ask)
}

func promptGuard(ctx context.Context, io paneIO, agent herdr.AgentInfo, ask *transcript.Ask) error {
	return driver.ScreenGuard(ctx, io, agent, ask, false)
}

func promptGuardOpts(ctx context.Context, io paneIO, agent herdr.AgentInfo, ask *transcript.Ask, force bool) error {
	return driver.ScreenGuard(ctx, io, agent, ask, force)
}

const (
	openclawExecDialog     = driver.ExecDialog
	openclawPluginDialog   = driver.PluginDialog
	openclawQuestionDialog = driver.QuestionDialog
)

func openclawDialog(ctx context.Context, g *openclaw.Gateway, a herdr.AgentInfo) (*dialog.Dialog, *openclaw.Pending, error) {
	return driver.OpenClawDialog(ctx, g, a)
}

func answerOpenclaw(ctx context.Context, g *openclaw.Gateway, a herdr.AgentInfo, body answerBody, dd *answerDedupe, now time.Time) (int, any) {
	return answerWith(ctx, driver.NewOpenClaw([]*openclaw.Gateway{g}, nil, nil), a, nil, body, dd, now)
}
