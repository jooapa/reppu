package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Actions of the code engine that are not model turns.

// undoFile reverts the last file change of this session.
func (app *App) undoFile() error {
	ch, err := app.Backups.Undo()
	if err != nil {
		return err
	}
	if data, err := os.ReadFile(filepath.Join(app.Root, ch.Path)); err == nil {
		app.Env.Files.RecordWrite(ch.Path, data, app.Agent.toolSeq)
	}
	app.Agent.Note(fmt.Sprintf("[note] the user undid your last change to %s; it is back to its previous state.", ch.Path))
	what := "restored"
	if !ch.Existed {
		what = "removed"
	}
	app.UI.Info(fmt.Sprintf("undo: %s %s", what, ch.Path))
	return nil
}

// rulesCommand handles /allow and /deny: with no pattern it lists the
// rules.
func (app *App) rulesCommand(action, arg string) error {
	ui := app.UI
	if arg == "" {
		ui.Info(fmt.Sprintf("allow: %s", strings.Join(app.policy().Allow, ", ")))
		ui.Info(fmt.Sprintf("always ask: %s", strings.Join(app.Cfg.Approval.AlwaysAsk, ", ")))
		if len(app.Rules.Deny) > 0 {
			ui.Info(fmt.Sprintf("deny: %s", strings.Join(app.Rules.Deny, ", ")))
		}
		return nil
	}
	if action == "allow" {
		app.Rules.AddAllow(arg)
	} else {
		app.Rules.AddDeny(arg)
	}
	if err := app.Rules.Save(); err != nil {
		return err
	}
	app.Env.Policy = app.policy()
	ui.Info(fmt.Sprintf("%s %q for this project", map[string]string{"allow": "allowed", "deny": "denied"}[action], arg))
	return nil
}

// sandboxOff lets the next command run without the sandbox, after asking.
func (app *App) sandboxOff(arg string) error {
	if arg != "off" {
		return errors.New("usage: /sandbox off (applies to the next command only)")
	}
	if !app.Env.Sandbox {
		app.UI.Info("the sandbox is not active")
		return nil
	}
	if app.UI.Confirm("run the next command WITHOUT the Landlock sandbox?") {
		app.Env.SandboxOffOnce = true
		app.UI.Info("the next command runs without the sandbox")
	}
	return nil
}
