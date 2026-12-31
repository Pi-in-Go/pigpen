package pi_typesafe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	pitypesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe-api"
	"github.com/MichaelKinsy/pigpen/components/pi-typesafe-api/hostmodel"
	"github.com/MichaelKinsy/pigpen/components/pi-typesafe-api/ui"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// actions are the /typesafe subcommands the usage text lists, in the original's order.
var actions = []string{"login", "logout", "setup", "status", "enable", "disable", "test", "playground", "model", "help"}

// backendAction is this port's addition (the own-model backend): it is completed but not part of the usage text.
const backendAction = "backend"

func cloudBackendChoices() string {
	names := []string{}
	for _, name := range []string{pitypesafe.BackendTypeSafe, pitypesafe.BackendOpenRouter, pitypesafe.BackendCommandCode,
		pitypesafe.BackendLiquid, pitypesafe.BackendSubQ, pitypesafe.BackendNace} {
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

func usageLine() string {
	return "Usage: /typesafe login | logout | setup | status | enable | disable | test | playground | model [status | download] | help. login and logout take a cloud backend name: " +
		cloudBackendChoices() + ". Set " + envBackend + "=warden-s1 for local offline evaluations."
}

func (s *state) registerCommand() {
	s.ext.RegisterCommand("typesafe", sdk.CommandOptions{
		Description: "TypeSafe login, consent, local Warden-S1 model, usage, sample test, and JSON playground",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			fields := strings.Fields(prefix)
			if len(fields) >= 2 && (fields[0] == "login" || fields[0] == "logout") {
				typed := strings.Join(fields[1:], " ")
				var items []sdk.AutocompleteItem
				for _, name := range []string{pitypesafe.BackendTypeSafe, pitypesafe.BackendOpenRouter, pitypesafe.BackendCommandCode,
					pitypesafe.BackendLiquid, pitypesafe.BackendSubQ, pitypesafe.BackendNace} {
					if strings.HasPrefix(name, typed) {
						items = append(items, sdk.AutocompleteItem{Value: fields[0] + " " + name, Label: name})
					}
				}
				if len(items) > 0 {
					return items, nil
				}
				return nil, nil
			}
			if len(fields) >= 2 && fields[0] == "model" {
				typed := strings.Join(fields[1:], " ")
				var items []sdk.AutocompleteItem
				for _, sub := range []string{"status", "download"} {
					if strings.HasPrefix(sub, typed) {
						items = append(items, sdk.AutocompleteItem{Value: "model " + sub, Label: sub})
					}
				}
				if len(items) > 0 {
					return items, nil
				}
				return nil, nil
			}
			var items []sdk.AutocompleteItem
			for _, a := range append(append([]string(nil), actions...), backendAction) {
				if strings.HasPrefix(a, prefix) {
					items = append(items, sdk.AutocompleteItem{Value: a, Label: a})
				}
			}
			return items, nil
		},
		Handler: s.command,
	})
}

func (s *state) reporter(ctx sdk.Context) func(text, level string) {
	return func(text, level string) {
		if ctx.HasUI() {
			ctx.Notify(text, level)
			return
		}
		_ = ctx.SendMessage(statusType, text, true, sdk.SendMessageOptions{})
	}
}

func contains(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

func (s *state) command(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.TrimSpace(args))
	action := "status"
	var rest []string
	if len(fields) > 0 {
		action = fields[0]
		rest = fields[1:]
	}
	report := s.reporter(ctx)
	err := s.run(ctx, action, rest, report)
	if err != nil {
		report(pitypesafe.SafeError(err, s.currentBackend()).Message, "error")
	}
	return nil
}

func (s *state) run(ctx sdk.Context, action string, rest []string, report func(string, string)) error {
	route := s.currentRoute()
	if action == "disable" {
		s.setEnabled(false)
		report("TypeSafe disabled for future agent calls. In-flight requests are not cancelled.", "info")
		return nil
	}
	if action == backendAction {
		return s.chooseBackend(append([]string{action}, rest...), report)
	}
	if action == "help" || !contains(actions, action) {
		level := "warning"
		if action == "help" {
			level = "info"
		}
		report(withOptionalLines(usageLine(), pitypesafe.WardenS1Credit), level)
		return nil
	}
	if action == "model" {
		return s.modelCommand(ctx, rest, route, report)
	}
	if action == "status" {
		return s.status(ctx, route, report)
	}
	// Invalid route carries no backend id: decline every command that would touch keys, consent, or the API.
	if !route.valid {
		if action == "login" || action == "logout" {
			report(route.err+" No key change fixes that, so /typesafe "+action+" does nothing: fix or unset "+envBackend+" first.", "warning")
		} else {
			report(route.err+" /typesafe "+action+" cannot run until "+envBackend+" names a valid backend or is unset.", "warning")
		}
		return nil
	}
	// A backend the command names, or this session's own backend when it names none, so the commands act on
	// what judgments actually use. resolveBackend refuses a name the registry does not know.
	var spec any = route.backend
	if len(rest) > 0 && rest[0] != "" {
		spec = rest[0]
	}
	config, err := pitypesafe.ResolveBackend(spec)
	if err != nil {
		return err
	}
	isActive := backendName(spec) == route.backend
	if action == "logout" {
		if config.Local {
			report(config.Label+" runs locally on 127.0.0.1 and stores no API key.", "info")
			return nil
		}
		removed := pitypesafe.ClearStoredAPIKey(spec)
		env := strings.TrimSpace(os.Getenv(config.KeyEnv))
		pitypesafe.ClearAuthState(spec)
		if isActive {
			s.resetClient()
		}
		if isActive && env == "" {
			s.setEnabled(false)
		}
		tail := ""
		if env != "" {
			tail = " " + config.KeyEnv + " is still set in the environment and takes precedence over a stored key."
		} else if isActive {
			tail = " Judgments are off for this session."
		}
		if removed {
			report("Removed the stored "+config.Label+" key at "+pitypesafe.CredentialsPath()+"."+tail, "info")
		} else {
			report("No stored "+config.Label+" key to remove."+tail, "info")
		}
		return nil
	}
	if action == "login" && config.Local {
		if route.backend == pitypesafe.BackendOwnModel {
			report("The own-model backend needs no key: it answers with the model PiG is configured with. Use /typesafe backend typesafe to use the TypeSafe API.", "info")
			return nil
		}
		report(config.Label+" runs locally on 127.0.0.1 and does not use an API key. Run /typesafe model download to install local weights or /typesafe model status to check it.", "info")
		return nil
	}
	if !ctx.HasUI() {
		if config.Local {
			report("This command needs interactive Pi. For headless local tool use, download weights via /typesafe model download and set PI_TYPESAFE_ENABLED=1 and "+envBackend+"=warden-s1 before launching Pi.", "warning")
			return nil
		}
		hint := ""
		if !route.config.Local {
			if auth, aerr := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: route.backend}); aerr == nil && auth.Kind == pitypesafe.KeyMissing {
				hint = s.consumeHint(hintMissingCloudKey)
			}
		}
		report(withOptionalLines("This command needs interactive Pi. For headless tool use, explicitly set PI_TYPESAFE_ENABLED=1 and "+config.KeyEnv+" before launching Pi.", hint), "warning")
		return nil
	}
	auth, err := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: route.backend})
	if err != nil {
		return err
	}
	authReport, err := pitypesafe.DescribeAuth(auth)
	if err != nil {
		return err
	}
	if action == "login" || (action == "setup" && !route.config.Local && auth.Kind == pitypesafe.KeyMissing) {
		// The one rule for every backend: the stored key is used unless the backend's variable is set, and then it wins.
		if strings.TrimSpace(os.Getenv(config.KeyEnv)) != "" {
			report(config.KeyEnv+" is set in the environment and takes precedence over a stored key. Unset it before using /typesafe login.", "warning")
			return nil
		}
		login, err := ui.LoginWithPrompt(ctx, ui.LoginOptions{Backend: spec, HTTPClient: s.opts.HTTPClient})
		if err != nil {
			return err
		}
		if login == nil {
			hint := ""
			if action == "setup" && !route.config.Local {
				if auth.Kind == pitypesafe.KeyMissing {
					hint = s.consumeHint(hintMissingCloudKey)
				}
			}
			report(withOptionalLines("Login cancelled; nothing was saved.", hint), "info")
			return nil
		}
		if isActive {
			s.resetClient()
			s.resetCallout()
		}
		proof := "verified with one request"
		if login.Models >= 0 {
			plural := "s"
			if login.Models == 1 {
				plural = ""
			}
			proof = fmt.Sprintf("verified (%d model%s available)", login.Models, plural)
		}
		nextStep := ""
		if isActive {
			if !s.isEnabled() {
				nextStep = " Run /typesafe enable to allow agent tool calls."
			}
		} else {
			nextStep = " " + envBackend + " is " + route.backend + "; set it to " + backendName(spec) + " to send judgments there."
		}
		report(fmt.Sprintf("%s key %s and saved to %s with owner-only permissions.%s", config.Label, proof, login.Path, nextStep), "info")
		return nil
	}
	budget := s.budgetBlock(route)
	if action == "setup" {
		if route.config.Local {
			if route.backend == pitypesafe.BackendOwnModel {
				report(withOptionalLines("The own-model backend needs no key: it answers with the model PiG is configured with. Run /typesafe test for one sample request or /typesafe enable to allow agent tool calls.", budget), levelFor(budget))
				return nil
			}
			if !auth.Usable {
				report("Warden-S1 local weights are not installed. Run /typesafe model download first, then /typesafe enable.", "warning")
				return nil
			}
			report(withOptionalLines("Warden-S1 local model is ready (no API key, $0). Run /typesafe test for one sample request or /typesafe enable to allow agent tool calls.", budget), levelFor(budget))
			return nil
		}
		current := "missing"
		switch auth.Kind {
		case pitypesafe.KeyEnvironment, pitypesafe.KeyStored:
			current = "configured via " + auth.KeyName
		case pitypesafe.KeyUnusable:
			current = "unusable — " + auth.Reason
		}
		report(withOptionalLines("Key "+current+". Run /typesafe test for one sample request or /typesafe enable to allow agent tool calls.", budget), levelFor(budget))
		return nil
	}
	if action == "enable" {
		if route.config.Local {
			if route.backend != pitypesafe.BackendOwnModel && !auth.Usable {
				report("Run /typesafe model download first: local Warden-S1 weights are not installed.", "warning")
				return nil
			}
		} else {
			if auth.Kind == pitypesafe.KeyMissing {
				hint := ""
				if !route.config.Local {
					hint = s.consumeHint(hintMissingCloudKey)
				}
				report(withOptionalLines("Run /typesafe login first: no API key is configured.", hint), "warning")
				return nil
			}
			if auth.Kind == pitypesafe.KeyUnusable {
				report("The stored key cannot be used. "+auth.Reason, "warning")
				return nil
			}
		}
		answer, err := ctx.Confirm("Enable TypeSafe for this session?", route.consent)
		if err != nil {
			return err
		}
		if confirmed, _ := answer.(bool); confirmed {
			s.setEnabled(true)
			report(fmt.Sprintf("TypeSafe enabled. Up to %d attempts in this session; /typesafe disable stops future agent calls.", pitypesafe.DefaultMaxRequests), "info")
		}
		return nil
	}
	_ = authReport
	return s.sample(ctx, route, action)
}

func backendName(spec any) string {
	if s, ok := spec.(string); ok {
		return s
	}
	if config, err := pitypesafe.ResolveBackend(spec); err == nil {
		if config.Name != "" {
			return config.Name
		}
		return config.Label
	}
	return ""
}

func levelFor(budget string) string {
	if budget != "" {
		return "warning"
	}
	return "info"
}

// budgetBlock surfaces an exhausted session attempt cap and a reached daily cap.
func (s *state) budgetBlock(route sessionRoute) string {
	client := s.peekClient()
	if client == nil {
		return ""
	}
	spend := client.GetSpend()
	sessionLimit := spend.Caps.MaxRequests
	if sessionLimit == 0 {
		sessionLimit = pitypesafe.DefaultMaxRequests
	}
	if spend.Session.RequestsStarted >= sessionLimit {
		return fmt.Sprintf("Session cap reached: %d/%d attempts in this session; no request will be submitted until session start/reload.", spend.Session.RequestsStarted, sessionLimit)
	}
	if b := spend.Blocked; b != nil {
		return fmt.Sprintf("Cap reached: %s %s/%s on %s; no request will be submitted until the local day rolls over.", b.Cap, num(b.Used), num(b.Limit), b.Day)
	}
	return ""
}

// sample is /typesafe test and /typesafe playground: validate, confirm, send, and show the result without
// putting it in the model's context.
func (s *state) sample(ctx sdk.Context, route sessionRoute, action string) error {
	var request any = mustParse(sampleJSON)
	if action == "playground" {
		pretty := indent(sampleJSON)
		answer, ok, err := ctx.Editor("TypeSafe request JSON · edit state and questions", pretty)
		text, _ := answer.(string)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		parsed, err := pitypesafe.ParseJSON([]byte(text))
		if err != nil {
			s.reporter(ctx)("Invalid JSON. Keep quoted strings on one line; nothing was sent.", "error")
			return nil
		}
		request = parsed
	}
	limits := route.config.Limits
	validated, err := pitypesafe.PrepareEvaluationRequest(request, pitypesafe.PrepareOptions{MaxInputBytes: toolMaxInputBytes(route), Limits: &limits})
	if err != nil {
		return err
	}
	consent := s.consentNow()
	answer, err := ctx.Confirm("Send this TypeSafe request?", route.consent)
	if confirmed, _ := answer.(bool); err != nil || !confirmed {
		return err
	}
	// The operator confirmed one destination; a backend switch while the dialog was open voids that.
	client, err := s.clientFor(consent)
	if err != nil {
		return err
	}
	goCtx, cancel := goContext(ctx)
	defer cancel()
	result, err := client.EvaluateRaw(goCtx, validated)
	if err != nil {
		return s.report(ctx, route, err)
	}
	s.resetCallout()
	// Playground results stay out of LLM context; the agent tool returns its own results normally.
	details, err := result.DetailsJSON()
	if err != nil {
		return err
	}
	return ctx.AppendEntry(entryType, json.RawMessage(details))
}

func mustParse(text string) any {
	v, err := pitypesafe.ParseJSON([]byte(text))
	if err != nil {
		panic(err)
	}
	return v
}

// indent is JSON.stringify(value, null, 2).
func indent(compact string) string {
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(compact), "", "  "); err != nil {
		return compact
	}
	return b.String()
}

func (s *state) status(ctx sdk.Context, route sessionRoute, report func(string, string)) error {
	enabled := s.isEnabled()
	word := "disabled"
	if enabled {
		word = "enabled"
	}
	client := s.peekClient()
	session := fmt.Sprintf("Session 0/%d attempts; no client yet in this session.", pitypesafe.DefaultMaxRequests)
	today := ""
	if client != nil {
		spend := client.GetSpend()
		session = fmt.Sprintf("Session %d/%d attempts, %d successful, %d failed, %d input tokens (~$%.4f).",
			spend.Session.RequestsStarted, pitypesafe.DefaultMaxRequests, spend.Session.RequestsSucceeded, spend.Session.RequestsFailed, spend.Session.InputTokens, spend.Session.EstimatedUSD)
		today = fmt.Sprintf("Today %d requests (%d ok, %d failed), %d input tokens, ~$%.4f.",
			spend.Today.RequestsStarted, spend.Today.RequestsSucceeded, spend.Today.RequestsFailed, spend.Today.InputTokens, spend.Today.EstimatedUSD)
	}
	limitsSentence := "Session limits reset on session start/reload; daily counters persist and caps come from client options or PI_TYPESAFE_MAX_* environment variables."
	if !route.valid {
		summary := strings.Join([]string{
			"TypeSafe: " + word + ".",
			"Backend: " + envBackend + " is invalid — " + route.err + " Judgments will fail.",
			session,
			limitsSentence,
		}, " ")
		report(withOptionalLines(summary, pitypesafe.WardenS1Credit), "warning")
		return nil
	}
	auth, err := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: route.backend})
	if err != nil {
		return err
	}
	authReport, err := pitypesafe.DescribeAuth(auth)
	if err != nil {
		return err
	}
	budget := s.budgetBlock(route)
	level := "info"
	if enabled && (authReport.Level == pitypesafe.LevelError || budget != "") {
		level = "warning"
	}
	backendLine := ""
	if route.config.Local {
		if route.backend == pitypesafe.BackendOwnModel {
			backendLine = route.config.Label + " backend: the model PiG is configured with."
		} else {
			host, _ := pitypesafe.BackendHost(route.backend)
			backendLine = route.config.Label + " backend: " + host + " (local daemon, no API key, $0)."
		}
	} else {
		host, _ := pitypesafe.BackendHost(route.backend)
		backendLine = route.config.Label + " backend: " + host + ", key from " + route.config.KeyEnv + "."
	}
	version := ""
	if !route.namesModel {
		if route.backend == pitypesafe.BackendOwnModel {
			model := "the model PiG is configured with"
			if ref, err := hostmodel.Active(ctx); err == nil {
				model = ref.Provider + "/" + ref.ID
			}
			version = "Model: " + model + "."
		} else {
			version = "Model: " + route.sentModel + "."
		}
	}
	hint := ""
	if !route.config.Local && auth.Kind == pitypesafe.KeyMissing {
		hint = s.consumeHint(hintMissingCloudKey)
	}
	parts := []string{"TypeSafe: " + word + ".", backendLine, authReport.Text, session, today, budget, version}
	if route.backend != pitypesafe.DefaultBackend && route.backend != pitypesafe.BackendOwnModel {
		parts = append(parts, "Set "+pitypesafe.ModelEnv+" to send another model.")
	}
	parts = append(parts, limitsSentence, route.consent)
	nonEmpty := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	report(withOptionalLines(strings.Join(nonEmpty, " "), hint, pitypesafe.WardenS1Credit), level)
	return nil
}

func mib(bytes int64) string { return fmt.Sprintf("%.1f", float64(bytes)/(1024*1024)) }

func (s *state) modelCommand(ctx sdk.Context, rest []string, route sessionRoute, report func(string, string)) error {
	sub := "status"
	if len(rest) > 0 && rest[0] != "" {
		sub = rest[0]
	}
	if sub == "status" {
		modelStatus := pitypesafe.GetWardenS1Status()
		stateText := fmt.Sprintf("not downloaded (%.1f MiB; run /typesafe model download)", modelStatus.ExpectedMiB)
		if modelStatus.Installed {
			stateText = fmt.Sprintf("installed and verified (%s MiB on disk, %d SHA-256 verified files)", mib(modelStatus.DownloadedBytes), modelStatus.ManifestFiles)
		} else if modelStatus.Incomplete {
			stateText = fmt.Sprintf("incomplete (%s of %.1f MiB; /typesafe model download resumes it)", mib(modelStatus.DownloadedBytes), float64(modelStatus.TotalBytes)/1024/1024)
		}
		backendText := "not active (set " + envBackend + "=warden-s1 and reload Pi to route judgments locally)."
		if route.valid && route.backend == pitypesafe.BackendWardenS1 {
			backendText = "active (" + envBackend + "=warden-s1; 127.0.0.1 loopback, no API key, $0)."
		}
		stateLine := "State: " + stateText
		if os.Getenv(pitypesafe.MockWeightsEnv) == "1" {
			stateLine += "; " + pitypesafe.MockWeightsEnv + "=1 runs synthetic weights"
		}
		if modelStatus.Diagnostic != "" {
			stateLine += "; " + modelStatus.Diagnostic
		}
		stateLine += "."
		lines := []string{
			fmt.Sprintf("Warden-S1 local model: runtime %s; repo %s (model %s).", modelStatus.Runtime, modelStatus.RepoID, modelStatus.ModelID),
			"Cache: " + modelStatus.ModelDir + ".",
			stateLine,
			"Backend: " + backendText,
			"Daemon: not running.",
			pitypesafe.WardenS1Credit,
		}
		report(strings.Join(lines, "\n"), "info")
		return nil
	}
	if sub == "download" {
		modelStatus := pitypesafe.GetWardenS1Status()
		report(fmt.Sprintf("Warden-S1 model download is not available in this PiG port. Expected %.1f MiB in %s; run /typesafe model status to check it.", modelStatus.ExpectedMiB, modelStatus.ModelDir), "warning")
		return nil
	}
	report(withOptionalLines("Usage: /typesafe model status | download.", pitypesafe.WardenS1Credit), "warning")
	return nil
}

func num(v float64) string {
	b, _ := pitypesafe.EncodeJSON(v)
	return string(b)
}

// chooseBackend switches between the TypeSafe API and the own-model backend. Consent is per destination, so a
// switch disables the tool until the operator enables it again.
func (s *state) chooseBackend(fields []string, report func(string, string)) error {
	current := s.currentBackend()
	if len(fields) < 2 {
		report(fmt.Sprintf("Judgment backend: %s. Options: %s (api.typesafe.ai), %s (the model PiG is configured with). Set PI_TYPESAFE_BACKEND before launch to choose the startup backend.",
			current, pitypesafe.BackendTypeSafe, pitypesafe.BackendOwnModel), "info")
		return nil
	}
	choice := fields[1]
	if choice != pitypesafe.BackendTypeSafe && choice != pitypesafe.BackendOwnModel {
		report(fmt.Sprintf("Unknown backend %q. Options: %s, %s.", choice, pitypesafe.BackendTypeSafe, pitypesafe.BackendOwnModel), "warning")
		return nil
	}
	if choice == current {
		report("Backend is already "+choice+".", "info")
		return nil
	}
	s.mu.Lock()
	s.route = routeFor(choice)
	s.consent++
	s.enabled = false
	s.client = nil
	s.calledOut = ""
	s.mu.Unlock()
	s.registerTool()
	destination := "api.typesafe.ai"
	if choice == pitypesafe.BackendOwnModel {
		destination = "the provider of the model PiG is configured with"
	}
	report(fmt.Sprintf("Backend set to %s for this session. TypeSafe is disabled: run /typesafe enable to consent to sending content to %s.", choice, destination), "info")
	return nil
}
