//go:build js && wasm

package page

import (
	"strings"
	"time"
)

// backgroundCommand reports whether a command is housekeeping.
//
// A read, a periodic sync or a discovery changes nothing the operator is holding, so it must
// not take the veil and must not stop them typing into the next field. The veil exists for
// work that was started by a press and whose result the press depends on.
func backgroundCommand(name string) bool {
	switch name {
	case "wallets.status", "engine.status", "engine.dashboard", "engine.list",
		"engine.show", "engine.reconcile", "engine.next", "engine.recovery-plan",
		"market.relays", "market.list", "market.matches",
		"activity.list", "state.get", "state.set", "ui.get",
		"head.discover", "head.saved", "head.sync",
		"identity.status", "proxy.status", "proxy.default":
		return true
	}

	return false
}

// statusHold is how long a finished background command stays readable in the bar.
const statusHold = 4 * time.Second

// beginBackground reports a housekeeping command in the bottom bar.
func beginBackground(state *app, command string) {
	state.statusGen++

	bar := element(ElementStatusBar)

	if bar.IsUndefined() {
		return
	}

	bar.Set("className", "status-bar busy")
	setText(ElementStatusText, "syncing: "+command)
	setText(ElementStatusDetail, "")
}

// endBackground reports the outcome of a housekeeping command, then returns the bar to idle.
//
// The generation counter makes a late timer a no-op: two overlapping reads would otherwise
// leave the bar holding the first one's text over the second one's state.
func endBackground(state *app, command string, ok bool, detail string) {
	state.statusGen++
	gen := state.statusGen

	bar := element(ElementStatusBar)

	if bar.IsUndefined() {
		return
	}

	stateClass := "status-bar"

	if !ok {
		stateClass = "status-bar bad"
	}

	bar.Set("className", stateClass)

	word := "ok"

	if !ok {
		word = "failed"
	}

	setText(ElementStatusText, command+": "+word)
	setText(ElementStatusDetail, detail)

	time.AfterFunc(statusHold, func() {
		if state.statusGen != gen {
			return
		}

		idle := element(ElementStatusBar)

		if idle.IsUndefined() {
			return
		}

		idle.Set("className", "status-bar idle")
		setText(ElementStatusText, "idle")
		setText(ElementStatusDetail, "")
	})
}

// statusProgress puts a long command's progress in the bar.
//
// A chain verification is minutes of work. It is reported where every other background
// command is reported, not on the veil, because the page stays usable while it runs.
func statusProgress(state *app, text string) {
	setText(ElementStatusText, text)
	setText(ElementStatusDetail, "")

	if bar := element(ElementStatusBar); !bar.IsUndefined() {
		bar.Set("className", "status-bar busy")
	}
}

// shorten keeps a result's first line for the bar; the panels keep the whole text.
func shorten(text string) string {
	text = strings.TrimSpace(text)

	if at := strings.IndexByte(text, '\n'); at >= 0 {
		text = text[:at]
	}

	if len(text) > 120 {
		text = text[:117] + "..."
	}

	return text
}
