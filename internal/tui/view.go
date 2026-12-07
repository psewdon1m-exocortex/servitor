package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"servitor/internal/console"
)

type row struct {
	text   string
	focus  bool
	accent bool
	raw    bool
}

func displayRepository(component console.Component) string {
	repository := strings.TrimSuffix(strings.TrimSuffix(component.FallbackURL, "/"), ".git")
	if component.ID == "updater" && repository == "https://github.com/psewdon1m-exocortex/updater" {
		return "https://github.com/psewdon1m-exocortex/servitor"
	}
	return component.FallbackURL
}

func recoveryConfigured(snapshot console.Snapshot, service string) bool {
	for _, configured := range snapshot.RecoveryServices {
		if configured == service {
			return true
		}
	}
	return false
}

func (m Model) View() string {
	width := min(m.width, 160)
	height := min(m.height, 80)
	if width < 24 || height < 8 {
		return ansi.Truncate("Terminal too small. Resize (24x8 minimum); Ctrl+C exits.", max(1, width-1), "")
	}
	content := m.rows()
	var lines []row
	focus := -1
	for _, line := range content {
		value := line.text
		if !line.raw {
			value = console.Text(value)
		}
		for _, part := range strings.Split(ansi.Wrap(value, max(1, width-4), ""), "\n") {
			if line.focus && focus < 0 {
				focus = len(lines)
			}
			lines = append(lines, row{text: part, focus: line.focus, accent: line.accent, raw: line.raw})
		}
	}
	available := height - 6
	start := min(max(0, m.offset), max(0, len(lines)-available))
	if focus >= 0 {
		if focus < start {
			start = focus
		}
		if focus >= start+available {
			start = focus - available + 1
		}
	}
	connection := "CONNECTING"
	if m.connected {
		connection = "CONNECTED"
	} else if m.errorText != "" {
		connection = "OFFLINE"
	}
	host := console.Text(m.snapshot.Host)
	if host == "" {
		host = "local host"
	}
	header := " EXOCORTEX / SERVITOR"
	if m.windowOnly {
		header = " EXOCORTEX / WINDOW"
	}
	if m.demo {
		header += "  [DEMO]"
	}
	status := " " + host + " | " + connection
	if !m.snapshot.ObservedAt.IsZero() {
		status += " | observed " + m.snapshot.ObservedAt.Local().Format("15:04:05")
	}
	if m.screen == confirm {
		header = " CONFIRM / " + title(m.pending.Component)
		if m.demo {
			header = " [DEMO]" + header
		}
		scope := m.pending.HeadID
		if scope == "" {
			scope = "shared host"
		}
		status = " " + console.Text(scope) + " | " + actionLabel(m.pending.Kind)
		if m.pending.Version != "" {
			status = " " + console.Text(scope) + " | update " + m.pending.Version
		}
	}
	output := []string{m.paint(ansi.Truncate(header, width-1, ""), true, false), ansi.Truncate(status, width-1, ""), strings.Repeat("-", width-1)}
	for index := 0; index < available; index++ {
		position := start + index
		if position < len(lines) {
			line := lines[position]
			prefix := "  "
			if line.focus {
				prefix = "> "
			}
			text := ansi.Truncate(prefix+line.text, width-1, "")
			if m.noColor && !line.raw {
				text = ansi.Strip(text)
			}
			output = append(output, m.paint(text, line.accent, line.focus))
		} else {
			output = append(output, "")
		}
	}
	output = append(output, strings.Repeat("-", width-1))
	foot := "Up/Down select  Enter open  Esc back"
	if m.screen == services {
		foot = "Up/Down select  Enter open  Esc exit"
	}
	if m.windowOnly && m.screen == details {
		foot = "Up/Down select  Enter open  Esc exit"
	}
	if m.screen == form {
		foot = "Tab/Up/Down field  Enter next  Esc cancel"
	}
	if m.screen == confirm {
		foot = "Up/Down choose  Enter accept  Esc cancel"
	}
	if m.screen == jobs || m.screen == help || m.screen == bots {
		foot = "Up/Down scroll  Enter open/back  Esc back"
	}
	if m.screen == result {
		foot = "Up/Down scroll  Enter continue  Esc back"
	}
	if width < 50 {
		foot = "Up/Down  Enter  Esc"
		if m.screen == form {
			foot = "Tab  Enter  Esc"
		}
	}
	if len(lines) > available && width >= 65 {
		foot = fmt.Sprintf("%d-%d/%d | %s", start+1, min(start+available, len(lines)), len(lines), foot)
	}
	output = append(output, ansi.Truncate(" "+foot, width-1, ""))
	// One spare column prevents autowrap on clients with delayed-wrap behavior.
	return strings.Join(output, "\n")
}

func (m Model) paint(text string, accent, focus bool) string {
	if m.noColor {
		return text
	}
	if focus {
		return "\x1b[1;36m" + text + "\x1b[0m"
	}
	if accent {
		return "\x1b[36m" + text + "\x1b[0m"
	}
	return text
}

func (m Model) rows() []row {
	var rows []row
	add := func(text string) { rows = append(rows, row{text: text}) }
	heading := func(text string) { rows = append(rows, row{text: text, accent: true}) }
	selectRow := func(text string, selected bool) { rows = append(rows, row{text: text, focus: selected}) }
	component := m.component()
	switch m.screen {
	case services:
		heading("SERVICE APPLICATIONS")
		add("Manage the applications on this host.")
		add("")
		for index, kind := range componentNames {
			item := m.observedComponent(kind)
			label := fmt.Sprintf("%-9s  %s", title(kind), item.Health)
			if m.width >= 65 && item.Version != "" {
				label += "  v" + item.Version
			}
			selectRow(label, index == m.selected)
		}
		add("")
		heading(title(component.ID))
		add(component.Detail)
		if component.FallbackURL != "" {
			add("Fallback release repository: " + displayRepository(component))
		} else {
			add("Fallback release repository: not configured")
		}
		if component.ID == "updater" && m.snapshot.KernelURL != "" {
			add("Host Kernel connection: " + m.snapshot.KernelURL + " (" + m.snapshot.HostID + ")")
		}
		if m.errorText != "" {
			add("")
			add(m.errorText)
		}
	case details:
		if m.backupDetails {
			heading("Servitor / " + title(component.ID))
		} else {
			heading(title(component.ID))
		}
		version := component.Version
		if version == "" {
			version = "unknown"
		}
		add("Process: " + component.Process + " | API: " + component.Health)
		add("Running version: " + version)
		add(component.Detail)
		if m.backupDetails && component.ManagedByServitor {
			add("Worker updates are delivered through Servitor.")
		} else if component.FallbackURL != "" {
			add("Fallback release repository: " + displayRepository(component))
		} else {
			add("Fallback release repository: not configured")
		}
		if component.ID == "updater" {
			if m.snapshot.KernelURL != "" {
				add("Host Kernel machine connection: " + m.snapshot.KernelURL + " (" + m.snapshot.HostID + ")")
			} else {
				add("Host Kernel machine connection: pending")
			}
			if m.snapshot.KernelAccess != "" {
				add("Kernel access: " + m.snapshot.KernelAccess)
			}
		}
		if !m.windowOnly {
			if recoveryConfigured(m.snapshot, component.ID) {
				add(title(component.ID) + " recovery storage: " + m.snapshot.RecoveryGatewayURL + " (configured independently)")
			} else {
				add(title(component.ID) + " recovery storage: pending")
			}
		}
		add("")
		if m.notice != "" {
			add(m.notice)
			add("")
		}
		for index, item := range m.menu() {
			selectRow(item.label, index == m.cursor)
		}
	case heads:
		heading(title(component.ID) + " / SELECT SERVICE")
		add("Choose the registered service providing configuration and release trust.")
		add("")
		for index, head := range m.headChoices {
			selectRow(head.ID+" ("+head.Service+")", index == m.cursor)
		}
	case form:
		heading(title(component.ID) + " / " + actionLabel(m.pending.Kind))
		if m.pending.Recovery != nil {
			add("Scope: shared host recovery; remote files are isolated under backups/<service>")
		} else if m.pending.Component == "window" {
			add("Scope: paired development PC; all Window diagnostic sources")
		} else if m.pending.Component == "wyvern" || m.pending.Component == "gryphon" && (m.pending.Kind == "update" || m.pending.Kind == "connect-bot") {
			add("Scope: all clients of the local " + title(m.pending.Component) + " instance")
		} else {
			add("Service: " + m.pending.HeadID)
		}
		if m.choice == "enroll" {
			add("Create a one-time setup code in Saturn > Synchronization.")
		}
		if m.choice == "connect-bot" {
			add("After registration, send the one-time /link command to this bot from its Telegram owner account.")
		}
		if m.choice == "connect-kernel" {
			add("Uses Servitor's host machine credential. Kernel grants it enrollment for this host instance.")
		}
		if m.choice == "set-kernel" {
			add("Enter a protected file path for an already authorized machine credential. The token is never shown or stored in this form.")
		}
		if m.choice == "recovery-configure" {
			add("Create this service's setup code in Saturn Synchronization. Servitor resolves Saturn through Kernel Register. The service token stays in a separate root-only file.")
		}
		if m.choice == "recovery-export" {
			add("Creates and publishes one independently encrypted service archive through Saturn Gateway. The encryption key is managed automatically. Export the recovery key once and keep it outside this host.")
		}
		if m.choice == "recovery-restore" {
			add("The archive restores one service only. Trusted binaries and its systemd unit must already be installed.")
		}
		if m.choice == "adapter-put" {
			add("A new Adapter needs an API key. Existing clients keep their selected bindings. Declare only capabilities supported by the chosen model.")
		}
		add("")
		for i, field := range m.fields {
			add(field.label)
			input := field.input
			input.Width = max(1, min(100, m.width-9))
			input.SetCursor(input.Position())
			rows = append(rows, row{text: input.View(), focus: m.cursor == i, raw: true})
			add("")
		}
		if m.notice != "" {
			add(m.notice)
		}
		selectRow("Continue to confirmation", m.cursor == len(m.fields))
	case confirm:
		heading("CONFIRM / " + title(m.pending.Component))
		add("Action: " + actionLabel(m.pending.Kind))
		if m.pending.Kind == "image-clean" && m.imagePlan != nil {
			add(fmt.Sprintf("Scope: %d reviewed Exocortex images; no volumes or other projects", len(m.imagePlan.Candidates)))
			add("Inventory is checked again under the host operation lock before deletion.")
		} else if m.pending.Recovery != nil {
			add("Scope: shared host recovery")
			if m.pending.Recovery.Service != "" {
				add("Recovery service: " + title(m.pending.Recovery.Service))
			}
		} else if m.pending.Component == "window" {
			add("Scope: paired development PC; all Window diagnostic sources")
		} else if m.pending.Component == "wyvern" {
			add("Scope: all clients of the local Wyvern instance")
		} else {
			add("Service: " + m.pending.HeadID)
		}
		if m.pending.Version != "" {
			add("Exact version: " + m.pending.Version)
		}
		selectRow("Cancel", m.cursor == 0)
		selectRow("Confirm "+strings.ToLower(actionLabel(m.pending.Kind)), m.cursor == 1)
		add("")
		if m.pending.Kind == "enroll" {
			add("The agent will be installed if needed and linked using the one-time code.")
		}
		if m.pending.Kind == "connect-bot" {
			add("Bot alias: " + m.pending.Alias)
			add("Gryphon will verify and retain the bot credential.")
		}
		if m.pending.Kind == "install" {
			add("Install or verify the shared helper using the configured signed release.")
		}
		if m.pending.Kind == "update" {
			add("The shared component may briefly restart. Other local services use this same component.")
		}
		if m.pending.Kind == "recovery-configure" {
			add("This service's one-time code is exchanged with Saturn; its permanent producer token is written to a private root-owned file and never displayed.")
		}
		if m.pending.Kind == "recovery-export" {
			add(title(m.pending.Recovery.Service) + " is briefly quiesced. Its scoped archive is validated before upload through Gateway.")
		}
		if m.pending.Kind == "recovery-restore" {
			add("Current state is transactionally replaced only for the selected service and rolled back if verification fails.")
		}
		if m.pending.Component == "window" && m.pending.Recovery != nil {
			add("Only the public PC pairing is included. Grants, live output and operator SSH credentials are excluded.")
			add("Window restarts with access closed. Restore replaces the paired PC, including an unpaired snapshot.")
		}
		if m.pending.Component == "wyvern" {
			if m.pending.Wyvern != nil {
				i := m.pending.Wyvern
				if i.AdapterID != "" {
					add("Adapter: " + i.AdapterID)
				}
				if i.Model != "" {
					add("Model: " + i.Model)
				}
				if i.ClientID != "" {
					add("Client: " + i.ClientID)
				}
				if m.pending.Kind == "client-grant" {
					add("Removing a grant clears only this client's affected bindings.")
				}
				if m.pending.Kind == "adapter-delete" {
					add("Deletion is refused while any client still uses this Adapter.")
				}
			}
			switch m.pending.Kind {
			case "drain":
				add("Pause admission for every client. Running requests can finish.")
			case "resume":
				add("Resume admission. Each client still needs a valid Adapter binding.")
			case "reload":
				add("Load and validate Kernel/Volt configuration. Invalid changes keep the last working snapshot.")
			}
		}
		if m.pending.Kind != "image-clean" {
			add("Accepted work continues if this terminal disconnects.")
		}
		if m.demo {
			add("DEMO: this only simulates the operation.")
		}
		if m.notice != "" {
			add(m.notice)
		}
	case result:
		heading(title(component.ID) + " / RESULT")
		if m.working {
			add("Please wait; the interface remains responsive.")
			add("")
		}
		if m.activeJob != nil {
			job := m.activeJob
			add("State: " + job.State)
			add(job.Summary)
			add("Job: " + job.ID)
			if job.PairCommand != "" {
				botLabel := "the new bot"
				if job.PairBotUsername != "" {
					botLabel = "@" + job.PairBotUsername
				}
				add("Send to " + botLabel + ": " + job.PairCommand)
				add("Expires: " + job.PairExpiresAt)
				add("After confirmation, services can select this bot in Settings.")
			}
			if job.HeadID != "" && job.Component != "gryphon" {
				if job.Component == "updater" && job.HeadID == "updater" {
					add("Service: Servitor")
				} else {
					add("Service: " + job.HeadID)
				}
			}
			if job.Version != "" {
				add("Version: " + job.Version)
			}
			if !job.Finished {
				add("Status refreshes automatically.")
			}
		} else if m.candidate != nil && !m.working {
			if m.candidate.HeadID != "" {
				add("Service: " + m.candidate.HeadID)
			}
			add("Installed: " + m.candidate.Installed)
			if m.candidate.SourceOrigin != "" {
				add("Release source: " + m.candidate.SourceOrigin)
			}
			if m.candidate.SourceReason != "" {
				add("Fallback reason: " + m.candidate.SourceReason)
			}
			if m.candidate.UpdateAvailable {
				add("Available: " + m.candidate.Available)
				add("Installation will independently verify signatures and checksums.")
				add("")
				heading("Enter: review update confirmation")
			} else {
				add("Already up to date.")
			}
		} else {
			for _, line := range m.resultLines {
				add(line)
			}
		}
		if m.errorText != "" {
			add("")
			add(m.errorText)
		}
	case jobs:
		heading(title(component.ID) + " / OPERATIONS")
		list := m.visibleJobs()
		if len(list) == 0 {
			add("No retained operations for this component.")
		}
		for index, job := range list {
			scope := job.HeadID
			if scope == "" {
				scope = "shared host"
			} else if job.Component == "updater" && scope == "updater" {
				scope = "Servitor"
			}
			selectRow(job.UpdatedAt.Local().Format("01-02 15:04")+"  "+job.State+"  "+scope, index == m.cursor)
		}
		if !m.connected {
			add("Offline: showing the last observed history.")
		}
	case bots:
		heading("GRYPHON / REGISTERED BOTS")
		if len(m.botList) == 0 {
			add("No registered bots.")
		}
		for _, bot := range m.botList {
			pairState := "awaiting /link"
			if bot.Paired {
				pairState = "paired"
			}
			add(bot.Alias + "  @" + bot.Username + "  " + bot.State + "  " + pairState)
		}
	case help:
		heading("HELP / " + title(component.ID))
		if component.ID == "window" {
			for _, line := range []string{
				"Pair: paste the development PC's ssh-ed25519 public key once. Window grants all registered diagnostic sources together.",
				"Open: choose 1–120 minutes. This TUI renews the grant; closing its SSH session stops access within 12 seconds.",
				"Codex opens a separate SSH connection as window@host using the paired key and the forced MCP command. It never runs on this host.",
				"Revoke access now closes the grant immediately. Start observed operator shell to share echoed commands and output; Codex cannot enter input.",
				"In the observed shell: sudo window capture-test smoke -- COMMAND [ARG...] saves a bounded test result for the agent.",
				"Observed shell: sudo window diagnose jobs|containers|logs|inspect|migrations. See Window README for arguments.",
				"Use the development PC's own SSH host-key verification. Never disable StrictHostKeyChecking.",
			} {
				add(line)
				add("")
			}
		}
		if m.windowOnly {
			add("Open Window from the windowops SSH account. Esc closes this console.")
			return rows
		}
		for _, line := range []string{
			"Use Up/Down and Enter. Esc returns; Ctrl+C exits. Tab moves between form fields.",
			"Refresh status observes local process state and the running API version. An active unit alone does not mean that its API is healthy.",
			"If the operator API is offline, check the Servitor service status and verify that the console and daemon versions match.",
			"For component failures: inspect sudo systemctl status " + strings.ToLower(title(component.ID)) + ".service on this host. Review configuration without copying credentials into logs.",
			"Host releases use Servitor's own Kernel connection first, then this component's TUI fallback if Kernel is unavailable. Every installation verifies its signature.",
			"Backup worker: create a setup code in Saturn > Synchronization. Verify the loopback export URL for the selected service. Schedules remain in Saturn.",
			"Gryphon: register a bot here, send its /link code once in Telegram, then select the paired bot in each service's Settings.",
			"Wyvern: install a missing gateway, connect it using the host machine credential, manage Adapters and client grants, then select an allowed Adapter in each service's Settings.",
			"Operation IDs survive console/SSH loss. Reopen operation history after reconnecting. Never assume a lost response means no operation started.",
			"Recovery: configure only installed services with their individual Saturn setup codes. Each component creates and restores its own archive under backups/<service>; no operation requires or reads neighboring pipelines.",
			"After Servitor self-update, the console reconnects. Relaunch servitor tui to use the new UI version. Host/daemon interruption follows existing recovery rules.",
			"Termius: use an ordinary SSH terminal with a PTY. Resize or rotate the screen freely. Special fonts and mouse support are unnecessary.",
			"Use servitor tui --no-color for monochrome. Use servitor tui --demo to explore synthetic data without privileges or service access.",
		} {
			add(line)
			add("")
		}
	}
	if m.snapshot.Notice != "" && m.screen == services {
		add("")
		add(m.snapshot.Notice)
	}
	return rows
}

func actionLabel(kind string) string {
	switch kind {
	case "set-source":
		return "Set fallback source"
	case "set-kernel":
		return "Set host Kernel connection"
	case "recovery-configure":
		return "Configure recovery storage"
	case "recovery-export":
		return "Create recovery archive"
	case "recovery-restore":
		return "Restore scoped recovery"
	case "image-clean":
		return "Clean reviewed Docker images"
	case "install":
		return "Install helper"
	case "enroll":
		return "Initialize backup project"
	case "connect-bot":
		return "Connect bot"
	case "update":
		return "Update component"
	case "reload":
		return "Reload configuration"
	case "drain":
		return "Pause new requests"
	case "resume":
		return "Resume requests"
	case "connect-kernel":
		return "Connect Kernel"
	case "adapter-put":
		return "Save Google Adapter"
	case "profile-put":
		return "Save Adapter profile"
	case "adapter-disable":
		return "Disable Adapter"
	case "adapter-enable":
		return "Enable Adapter"
	case "adapter-delete":
		return "Delete Adapter"
	case "client-grant":
		return "Change client grants"
	case "client-revoke":
		return "Revoke client"
	}
	return kind
}
