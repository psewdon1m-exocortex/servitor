package tui

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"servitor/internal/console"
)

func loaded() Model {
	demo := NewDemo()
	m := New(demo, context.Background(), true, true)
	next, _ := m.Update(snapshotMsg{snapshot: demo.snapshot})
	return next.(Model)
}

func TestWindowOnlyOperatorCannotNavigateOrSubmitOtherComponents(t *testing.T) {
	demo := NewDemo()
	m := NewWindowOnly(demo, context.Background(), true)
	next, _ := m.Update(snapshotMsg{snapshot: demo.snapshot})
	m = next.(Model)
	if m.screen != details || m.component().ID != "window" {
		t.Fatal("restricted operator did not open Window directly")
	}
	for _, item := range m.menu() {
		if item.action == "back" || strings.HasPrefix(item.action, "recovery-") {
			t.Fatal("restricted menu exposes other applications")
		}
	}
	m = key(m, tea.KeyLeft)
	if m.screen != details {
		t.Fatal("left arrow escaped the Window section")
	}
	next, _ = m.choose("set-kernel")
	m = next.(Model)
	if m.screen != details || m.pending.Component != "" {
		t.Fatal("restricted operator opened host Kernel configuration")
	}
	for _, action := range []string{"recovery-configure", "recovery-configure-override", "recovery-export", "recovery-key-export", "recovery-restore"} {
		next, _ := m.choose(action)
		if restricted := next.(Model); restricted.screen != details || restricted.pending.Recovery != nil {
			t.Fatal("restricted Window operator opened recovery", action)
		}
	}
	m.pending = console.Action{Component: "window", Kind: "recovery-key-export", Recovery: &console.RecoveryInput{Service: "window", KeyPath: "/var/lib/updater/window-key.json"}}
	if _, command := m.submit(); command != nil {
		t.Fatal("restricted Window operator exported a recovery key")
	}
	m.pending = console.Action{Component: "updater", Kind: "update"}
	m.screen = confirm
	next, command := m.submit()
	m = next.(Model)
	if command != nil || !strings.Contains(m.notice, "limited to Window") {
		t.Fatal("restricted operator submitted a non-Window action")
	}
	m = key(m, tea.KeyEsc)
	if m.screen != details || m.component().ID != "window" {
		t.Fatal("escape left the Window section")
	}
}
func send(m Model, msg tea.Msg) Model     { next, _ := m.Update(msg); return next.(Model) }
func key(m Model, kind tea.KeyType) Model { return send(m, tea.KeyMsg{Type: kind}) }

func TestServitorBrandAcrossOperatorMenus(t *testing.T) {
	m := loaded()
	m.width, m.height = 120, 80
	m.snapshot.Components[0].FallbackURL = "https://github.com/psewdon1m-exocortex/updater.git"
	repository := "https://github.com/psewdon1m-exocortex/servitor"
	for _, check := range []struct {
		screen screen
		want   string
	}{
		{services, "Servitor"},
		{details, "Configure Servitor recovery storage"},
		{help, "HELP / Servitor"},
		{jobs, "Servitor / OPERATIONS"},
		{result, "Servitor / RESULT"},
	} {
		m.screen = check.screen
		view := m.View()
		if !strings.Contains(view, "EXOCORTEX / SERVITOR") || !strings.Contains(view, check.want) ||
			strings.Contains(strings.ToLower(view), "updater") {
			t.Errorf("screen %v did not use the Servitor brand:\n%s", check.screen, view)
		}
		if (check.screen == services || check.screen == details) && !strings.Contains(view, repository) {
			t.Errorf("screen %v did not display the canonical fallback repository", check.screen)
		}
	}
	next, _ := m.choose("set-source")
	edit := next.(Model)
	if value := edit.fields[0].input.Value(); value != repository {
		t.Errorf("repository form seed = %q, want %q", value, repository)
	}
	if m.snapshot.Components[0].FallbackURL != "https://github.com/psewdon1m-exocortex/updater.git" {
		t.Fatal("displaying the official repository mutated the observed configuration")
	}
}

func TestServitorRecoveryConfirmationPreservesWireContract(t *testing.T) {
	for _, check := range []struct {
		action, display, wire string
	}{
		{"recovery-export", "CREATE SERVITOR RECOVERY", "CREATE UPDATER RECOVERY"},
		{"recovery-restore", "RESTORE SERVITOR", "RESTORE UPDATER"},
		{"recovery-restore-legacy", "RESTORE SERVITOR", "RESTORE UPDATER"},
	} {
		m := loaded()
		m.width, m.height = 120, 80
		next, _ := m.choose(check.action)
		m = next.(Model)
		if !strings.Contains(m.View(), "Type "+check.display) {
			t.Fatalf("%s does not show the new confirmation phrase", check.action)
		}
		if check.action != "recovery-export" {
			m.fields[0].input.SetValue(filepath.Join(t.TempDir(), "archive.exorecovery"))
		}
		if check.action == "recovery-restore-legacy" {
			m.fields[1].input.SetValue("fixture archive passphrase")
		}
		m.fields[len(m.fields)-1].input.SetValue(check.display)
		m.cursor = len(m.fields)
		m = key(m, tea.KeyEnter)
		if m.screen != confirm || m.pending.Recovery.Confirmation != check.wire ||
			m.pending.Component != "updater" || m.pending.Recovery.Service != "updater" ||
			!strings.Contains(m.View(), "CONFIRM / Servitor") {
			t.Fatalf("%s did not preserve the recovery contract: %s", check.action, m.notice)
		}
	}
}

func TestArrowsAndNoVimBindings(t *testing.T) {
	m := loaded()
	for _, letter := range "hjkl" {
		m = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{letter}})
	}
	if m.selected != 0 {
		t.Fatal("letter keys navigated")
	}
	m = key(m, tea.KeyDown)
	m = key(m, tea.KeyEnter)
	if m.selected != 1 || m.screen != details {
		t.Fatal("arrows did not open Gryphon")
	}
	m = key(m, tea.KeyEsc)
	if m.screen != services {
		t.Fatal("Escape did not return")
	}
}

func TestServitorBackupWorkerMenuPreservesEnrollmentAndRecovery(t *testing.T) {
	m := loaded()
	for _, row := range m.rows() {
		if strings.Contains(row.text, "Neptune") || strings.Contains(row.text, "Backup worker") {
			t.Fatalf("backup worker appears as an application: %s", row.text)
		}
	}
	for i := range m.snapshot.Components {
		if m.snapshot.Components[i].ID == "neptune" {
			m.snapshot.Components[i].ManagedByServitor = true
		}
	}
	m = key(m, tea.KeyEnter)
	for m.menu()[m.cursor].action != "backup" {
		m = key(m, tea.KeyDown)
		if m.cursor == len(m.menu())-1 {
			t.Fatal("Servitor does not offer the backup submenu")
		}
	}
	m = key(m, tea.KeyEnter)
	if !m.backupDetails || !strings.Contains(m.View(), "Servitor / Backup worker") {
		t.Fatal("backup operations are not nested under Servitor")
	}
	for _, item := range m.menu() {
		switch item.action {
		case "check", "set-source", "install":
			t.Fatalf("adopted worker offers legacy release management: %s", item.label)
		}
	}
	next, _ := m.choose("enroll")
	m = next.(Model)
	if m.screen != heads || len(m.headChoices) != 2 {
		t.Fatal("backup enrollment no longer selects eligible registered services")
	}
	m = key(m, tea.KeyEnter)
	if m.screen != form || m.pending.Component != "neptune" || m.pending.Kind != "enroll" {
		t.Fatal("backup menu did not preserve the enrollment action contract")
	}
	m = key(m, tea.KeyEsc)
	m = key(m, tea.KeyEsc)
	if m.screen != details || m.backupDetails || m.component().ID != "updater" {
		t.Fatal("Escape did not return to Servitor")
	}
}

func TestCredentialFormPasteResizeAndCancel(t *testing.T) {
	m := loaded()
	m.selected = 1
	next, _ := m.choose("connect-bot")
	m = next.(Model)
	if m.screen != form || m.pending.HeadID != "" {
		t.Fatal("bot registration unexpectedly required a service")
	}
	m.fields[0].input.SetValue("private-bot")
	m.cursor = 1
	m.fields[0].input.Blur()
	m.fields[1].input.Focus()
	secret := "123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZabcd"
	m = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(secret), Paste: true})
	if m.fields[1].input.Value() != secret || m.screen != form {
		t.Fatal("paste was not treated as input")
	}
	for _, size := range [][2]int{{80, 24}, {40, 16}, {100, 32}, {24, 8}} {
		m = send(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		if strings.Contains(m.View(), secret) {
			t.Fatal("credential rendered in terminal")
		}
		if size[0] >= 40 && !strings.Contains(m.View(), "****") {
			t.Fatalf("masked input is not visible: %s", m.View())
		}
		if m.fields[1].input.Value() != secret {
			t.Fatal("resize lost credential input")
		}
	}
	m = key(m, tea.KeyEsc)
	if len(m.fields) != 0 || m.pending.BotToken != "" {
		t.Fatal("cancel retained credential fields")
	}
}

func TestRecoveryConfigurationIsIndependentAndMaskedForEveryHostService(t *testing.T) {
	for selected, service := range append(append([]string{}, componentNames...), "neptune") {
		m := loaded()
		if service == "neptune" {
			m.backupDetails = true
		} else {
			m.selected = selected
		}
		found := map[string]bool{}
		for _, item := range m.menu() {
			if strings.HasPrefix(item.action, "recovery-") {
				found[item.action] = true
			}
		}
		if !found["recovery-configure"] {
			t.Fatal(service, "menu is missing recovery-configure")
		}
		if m.component().Installed && (!found["recovery-export"] || !found["recovery-restore"]) {
			t.Fatal(service, "installed service is missing export or restore")
		}
		if !m.component().Installed && (found["recovery-export"] || found["recovery-restore"]) {
			t.Fatal(service, "absent service exposes export or restore")
		}
		next, _ := m.choose("recovery-configure")
		m = next.(Model)
		if m.screen != form || len(m.fields) != 1 || m.pending.Component != service || m.pending.Recovery.Service != service {
			t.Fatal(service, "recovery configuration form is not independently scoped")
		}
		code := strings.Repeat(service[:1], 32)
		m.fields[0].input.SetValue(code)
		if strings.Contains(m.View(), code) {
			t.Fatal("setup code is visible in the terminal", service)
		}
		m = key(m, tea.KeyEsc)
		if len(m.fields) != 0 || m.pending.Recovery != nil {
			t.Fatal("cancel retained recovery enrollment code", service)
		}
	}
}

func TestRecoveryFormsUseAutomaticKeysAndKeepLegacyRestoreSeparate(t *testing.T) {
	m := loaded()
	m.selected = 0
	next, _ := m.choose("recovery-export")
	formModel := next.(Model)
	if len(formModel.fields) != 1 || strings.Contains(strings.ToLower(formModel.fields[0].label), "passphrase") {
		t.Fatal("new archive requires a password")
	}
	next, _ = m.choose("recovery-restore")
	formModel = next.(Model)
	if len(formModel.fields) != 3 || formModel.fields[1].label != "Recovery key file (empty: use this host key)" {
		t.Fatal("normal restore does not use a key file")
	}
	next, _ = m.choose("recovery-restore-legacy")
	formModel = next.(Model)
	if formModel.pending.Kind != "recovery-restore" || formModel.fields[1].label != "Legacy archive passphrase" {
		t.Fatal("legacy restore is unavailable")
	}
	next, _ = m.choose("recovery-configure-override")
	formModel = next.(Model)
	if formModel.pending.Kind != "recovery-configure" || len(formModel.fields) != 2 {
		t.Fatal("advanced origin override unavailable")
	}
	next, _ = m.choose("recovery-key-export")
	formModel = next.(Model)
	if len(formModel.fields) != 1 || strings.Contains(formModel.View(), "secret recovery key") {
		t.Fatal("key export is not a private-file operation")
	}
}

func TestGryphonCheckDoesNotChooseService(t *testing.T) {
	m := loaded()
	m.selected = 1
	next, command := m.choose("check")
	m = next.(Model)
	if command == nil || m.screen != result || !m.working || len(m.headChoices) != 0 {
		t.Fatal("shared Gryphon check opened a service chooser")
	}
}

func TestWyvernCheckDoesNotChooseService(t *testing.T) {
	m := loaded()
	m.selected = 2
	next, command := m.choose("check")
	m = next.(Model)
	if command == nil || m.screen != result || !m.working || len(m.headChoices) != 0 {
		t.Fatal("shared Wyvern check opened a service chooser")
	}
}

func TestMissingSharedHelpersOfferInstallation(t *testing.T) {
	for _, id := range []string{"neptune", "gryphon", "wyvern"} {
		m := loaded()
		m.backupDetails = id == "neptune"
		for index, name := range componentNames {
			if name == id {
				m.selected = index
			}
		}
		for index := range m.snapshot.Components {
			if m.snapshot.Components[index].ID == id {
				m.snapshot.Components[index].Installed = false
			}
		}
		found := false
		for _, item := range m.menu() {
			if item.action == "install" {
				found = true
			}
			if item.action == "check" {
				t.Fatalf("missing %s offered an update check instead of installation", id)
			}
		}
		if !found {
			t.Fatalf("missing %s has no TUI installation action", id)
		}
	}
}

func TestPairingCommandSurvivesStatusRefresh(t *testing.T) {
	m := loaded()
	m.screen = result
	m.activeJob = &console.Job{ID: "pair-1", Component: "gryphon", PairCommand: "/link ABCDE234", PairExpiresAt: "2026-09-27T12:00:00Z", PairBotUsername: "sample_bot"}
	snapshot := m.snapshot
	snapshot.Jobs = []console.Job{{ID: "pair-1", Component: "gryphon", State: "COMPLETED", Finished: true}}
	m = send(m, snapshotMsg{snapshot: snapshot})
	if m.activeJob == nil || m.activeJob.PairCommand != "/link ABCDE234" {
		t.Fatal("status refresh discarded one-time pairing command")
	}
}

func TestConfirmDefaultsToCancelAndPasteCannotSubmit(t *testing.T) {
	m := loaded()
	m.selected = 1
	m.screen = confirm
	m.pending = console.Action{Component: "gryphon", Kind: "install", HeadID: "saturn"}
	m = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("\n\rconfirm"), Paste: true})
	if m.cursor != 0 || m.screen != confirm {
		t.Fatal("paste navigated confirmation")
	}
	m = key(m, tea.KeyEnter)
	if m.screen != details || m.working {
		t.Fatal("default confirmation mutated the host")
	}
	m.screen = confirm
	m.pending = console.Action{Component: "gryphon", Kind: "install", HeadID: "saturn"}
	m = key(m, tea.KeyDown)
	next, command := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if command == nil || !m.working || m.waitingRequest == "" {
		t.Fatal("explicit confirmation did not submit")
	}
	if m.pending.BotToken != "" || len(m.fields) != 0 {
		t.Fatal("submission retained form")
	}
	next, duplicate := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if duplicate != nil {
		t.Fatal("Enter duplicated an in-flight operation")
	}
	m = send(next.(Model), command())
	if m.activeJob == nil || !m.activeJob.Finished {
		t.Fatal("did not show durable job receipt")
	}
}

func TestImageCleanupNeedsFreshPlanAndExplicitConfirmation(t *testing.T) {
	m := loaded()
	m.screen = result
	m.imagePlan = &console.ImagePlan{ID: strings.Repeat("a", 64), Candidates: []console.ImageItem{{ID: "sha256:" + strings.Repeat("b", 64)}}}
	m = key(m, tea.KeyEnter)
	if m.screen != confirm || m.pending.Kind != "image-clean" || m.cursor != 0 {
		t.Fatal("reviewed image plan did not open a default-cancel confirmation")
	}
	m = key(m, tea.KeyEnter)
	if m.working || m.screen != details {
		t.Fatal("default image confirmation submitted cleanup")
	}
	m.screen = result
	m.imagePlan = &console.ImagePlan{ID: strings.Repeat("a", 64), Candidates: []console.ImageItem{{ID: "sha256:" + strings.Repeat("b", 64)}}}
	m = key(m, tea.KeyEnter)
	m = key(m, tea.KeyDown)
	next, command := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if command == nil || !m.working || m.waitingRequest != "" {
		t.Fatal("explicit image confirmation did not submit a synchronous request")
	}
	m = send(m, command())
	if m.imagePlan != nil || m.working {
		t.Fatal("completed image cleanup left a reusable plan")
	}
}

func TestReconnectRecoversUncertainRequest(t *testing.T) {
	m := loaded()
	m.screen = result
	m.waitingRequest = "tui-uncertain-request-123"
	m = send(m, snapshotMsg{err: errors.New("socket disconnected")})
	if m.connected || len(m.snapshot.Jobs) == 0 {
		t.Fatal("lost last observation")
	}
	job := console.Job{ID: "durable-job", RequestID: m.waitingRequest, Component: "neptune", State: "COMPLETED", Summary: "Verified", Finished: true, UpdatedAt: time.Now()}
	snapshot := m.snapshot
	snapshot.Jobs = []console.Job{job}
	m = send(m, snapshotMsg{snapshot: snapshot})
	if !m.connected || m.activeJob == nil || m.activeJob.ID != job.ID || m.waitingRequest != "" {
		t.Fatal("reconnect did not match server request id")
	}
}

func TestAllScreensStayInsideTerminalAndExposeFocusedAction(t *testing.T) {
	for _, size := range [][2]int{{24, 8}, {32, 12}, {40, 16}, {80, 24}, {120, 40}, {200, 100}} {
		for _, page := range []screen{services, details, heads, form, confirm, result, jobs, help, bots} {
			m := loaded()
			m.width = size[0]
			m.height = size[1]
			m.screen = page
			m.backupDetails = page != services
			m.headChoices = m.snapshot.Heads
			m.pending = console.Action{Component: "neptune", Kind: "enroll", HeadID: "kernel"}
			m.fields = []field{newField("Export URL", strings.Repeat("long-url-", 20), false, 512), newField("Setup code", "synthetic-secret", true, 32)}
			m.resultLines = []string{strings.Repeat("long response ", 100)}
			m.botList = []console.Bot{{Alias: strings.Repeat("bot", 70)}}
			if page == details {
				m.cursor = len(m.menu()) - 1
			}
			if page == form {
				m.cursor = len(m.fields)
			}
			view := m.View()
			lines := strings.Split(view, "\n")
			if len(lines) > size[1] {
				t.Fatalf("page %v: %d lines exceed %d", page, len(lines), size[1])
			}
			for _, line := range lines {
				if ansi.StringWidth(line) >= size[0] {
					t.Fatalf("page %v: line wraps at %d columns: %q", page, size[0], line)
				}
			}
			if page == details && !strings.Contains(view, "Back to") {
				t.Fatalf("focused action is invisible in %v: %s", size, view)
			}
			if strings.Contains(view, "synthetic-secret") {
				t.Fatal("secret leaked")
			}
		}
	}
}

func TestUntrustedLabelsCannotSendTerminalControl(t *testing.T) {
	m := loaded()
	m.snapshot.Host = "host\x1b]52;c;c2VjcmV0\a"
	m.snapshot.Components[0].Detail = "before\x1b[2Jafter\u202e"
	view := m.View()
	if strings.ContainsAny(view, "\x1b\a\u202e") || strings.Contains(view, "c2VjcmV0") {
		t.Fatal("terminal control reached renderer")
	}
}

func TestOfflineMutationsAreDisabled(t *testing.T) {
	m := loaded()
	m.connected = false
	m.screen = details
	for _, action := range []string{"check", "install", "enroll", "connect-bot", "bots"} {
		next, cmd := m.choose(action)
		if cmd != nil || next.(Model).screen != details {
			t.Fatalf("offline action %s was dispatched", action)
		}
	}
}
