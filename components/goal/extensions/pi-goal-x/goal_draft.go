package pi_goal_x

import (
	"strconv"
	"strings"
)

type goalDraftingFocus string // "goal" | "sisyphus"

type goalConfirmationIntentLike struct {
	focus         goalDraftingFocus
	originalTopic string
	startedAt     *float64
}

type draftProposalInput struct {
	intent            *goalConfirmationIntentLike
	hasUnfinishedGoal bool
	objective         string
	sisyphus          bool
	draftId           string
}

type draftProposalValidation struct {
	ok               bool
	objective        string
	expectedSisyphus bool
	message          string
	clearDrafting    bool
}

type toolGateDecision struct {
	block  bool
	reason string
}

func formatModeLabel(sisyphus bool) string {
	if sisyphus {
		return "Sisyphus (prompt/criteria style)"
	}
	return "Normal goal"
}

func formatPrefixedLines(content string) []string {
	lines := []string{}
	for _, rawLine := range strings.Split(content, "\n") {
		trimmed := jsTrim(rawLine)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "│") {
			lines = append(lines, rawLine)
		} else {
			lines = append(lines, "│   "+rawLine)
		}
	}
	return lines
}

func formatSection(title, content string) []string {
	return append([]string{"", "─── " + title + " ───", ""}, formatPrefixedLines(content)...)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func buildDraftConfirmationText(focus goalDraftingFocus, originalTopic, objective string, autoContinue bool) string {
	lines := []string{"● Goal draft ready for confirmation.", "", "─── Draft Details ───"}
	lines = append(lines, "│   Mode: "+formatModeLabel(focus == "sisyphus"))
	lines = append(lines, "│   Auto-continue: "+yesNo(autoContinue))
	lines = append(lines, formatSection("Original Topic", jsTrim(originalTopic))...)
	lines = append(lines, formatSection("Proposed Goal", objective)...)
	return strings.Join(lines, "\n")
}

func buildTweakConfirmationText(currentObjective, newObjective, changeSummary string, sisyphus bool, tasks []*jsObject) string {
	lines := []string{"● Goal tweak ready for confirmation.", "", "─── Draft Details ───"}
	lines = append(lines, "│   Mode: "+formatModeLabel(sisyphus))
	lines = append(lines, formatSection("Change", changeSummary)...)
	lines = append(lines, formatSection("Current Objective", currentObjective)...)
	lines = append(lines, formatSection("Proposed New Objective", newObjective)...)
	if len(tasks) > 0 {
		lines = append(lines, "", "┌─ TASKS ─────────────────────────────────────┐")
		lines = append(lines, renderConfirmationTasks(tasks, 0)...)
		lines = append(lines, "└──────────────────────────────────────────────┘")
	}
	return strings.Join(lines, "\n")
}

// evaluateDraftingToolGate: confirmation is prompt-guided, never runtime-enforced.
func evaluateDraftingToolGate(toolName string) toolGateDecision {
	return toolGateDecision{block: false}
}

// goal_question is a legacy alias of goal_questionnaire: the questionnaire accepts
// either the single-question or the questions form.
func (c *core) draftQuestionAliasTool(params map[string]any) (any, error) {
	if _, ok := params["questions"]; ok {
		return c.draftQuestionnaireTool(params)
	}
	return c.draftQuestionTool(params)
}

func validateGoalDraftProposal(input draftProposalInput) draftProposalValidation {
	if input.intent == nil {
		return draftProposalValidation{message: "propose_goal_draft REJECTED: no /goal, /sisyphus, or /goal-tweak guided draft is in progress."}
	}
	expected := input.intent.focus == "sisyphus"
	if input.sisyphus != expected {
		cmd := "/goal"
		if expected {
			cmd = "/sisyphus"
		}
		return draftProposalValidation{message: "propose_goal_draft REJECTED (focus gate): the user invoked " + cmd + " but you passed sisyphus=" + boolStr(input.sisyphus) + ". Set sisyphus=" + boolStr(expected) + " to match their choice."}
	}
	objective := jsTrim(input.objective)
	if objective == "" {
		return draftProposalValidation{message: "propose_goal_draft REJECTED: objective is empty."}
	}
	return draftProposalValidation{ok: true, objective: objective, expectedSisyphus: expected}
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func goalDraftingPrompt(topic string, focus goalDraftingFocus, styles ...string) string {
	style := "ask"
	if len(styles) > 0 && styles[0] == "propose" {
		style = "propose"
	}
	t := jsTrim(topic)
	if t == "" {
		t = "(no topic provided — ask the user what they want to accomplish)"
	}
	safeTopic := promptSafeObjective(t)
	header := "[GOAL CONFIRMATION focus=goal]\nThe user invoked guided goal drafting (/goal). Help turn their request into a confirmed goal contract. Do NOT start substantive work yet."
	if focus == "sisyphus" {
		header = "[GOAL CONFIRMATION focus=sisyphus]\nThe user invoked Sisyphus intent discussion (/sisyphus). Help turn their request into a confirmed goal contract. Do NOT start substantive work yet."
	}
	commonProtocol := []string{
		"How to draft:",
		"- Keep this a short conversation. Do not start the work until the user confirms.",
	}
	if style == "propose" {
		commonProtocol = append(commonProtocol,
			"- Do not interview the user. Call propose_goal_draft right away. Where the request is unclear, pick a sensible default and list it on an \"Assumptions:\" line in the objective, so the user can correct it before confirming.",
			"- Read-only research is fine if it helps define the goal.",
		)
	} else {
		commonProtocol = append(commonProtocol,
			"- If the request is vague, ask a focused question with a recommended default. goal_question or goal_questionnaire shows questions in a dialog; plain chat is fine too.",
			"- Read-only research is fine if it helps define the goal.",
			"- Make the objective, success criteria, boundaries, constraints and blocker rule clear. Keep asking until they are. If the request already covers them, propose right away.",
		)
	}
	commonProtocol = append(commonProtocol,
		"- If the work splits into milestones you can track, you MUST pass them in the `tasks` parameter of `propose_goal_draft`, so the user confirms the goal and tasks together. Simple goals need no tasks. Once the goal exists, set_goal_tasks changes the task list.",
		"- Set token_budget only if the user asked for a budget or spend limit. Never estimate one.",
		"- propose_goal_draft opens a dialog that shows the full proposal. Call it with the complete structured proposal. The tool call renderer is the scrollable, complete human presentation of the objective and task tree — do NOT duplicate the full proposal in a preceding prose message. Confirm creates and focuses the goal; Continue Chatting keeps the draft open.",
		"- create_goal and the other goal tools are blocked during a draft. Use propose_goal_draft.",
	)
	goalFocusItems := []string{
		"For /goal, propose a normal goal in this shape when ready:",
		"=== Goal ===",
		"Objective: <one-sentence outcome>",
		"Success criteria: <observable evidence the goal is done>",
		"Boundaries: <in scope / out of scope>",
		"Constraints: <hard rules>",
		"Verification contract: <optional — what verification evidence is required before marking complete, e.g. 'Run npm test (0 failures), grep for remaining references, re-read requirements and confirm every item is addressed'. To have the extension run a check itself before the audit, add: Verify command: `npm test`. If the user names a command that checks the work, include it in exactly that form.>",
		"If blocked: <default = stop and ask the user>",
		"Put this whole block, headings included, in the objective argument of propose_goal_draft. The headings are not separate arguments.",
	}
	sisyphusFocusItems := []string{
		"For /sisyphus, remember that Sisyphus is a prompt/criteria style, not a separate step-counter mechanism.",
		"Propose a Sisyphus goal in this shape when ready:",
		"=== Sisyphus Goal ===",
		"Objective: <one-sentence outcome>",
		"Success criteria: <observable evidence the whole ordered goal is done>",
		"Boundaries: <in scope / out of scope>",
		"Constraints: <hard rules, files not to touch, etc.>",
		"Verification contract: <optional — what verification evidence is required before marking complete. To have the extension run a check itself before the audit, add: Verify command: `npm test`. If the user names a command that checks the work, include it in exactly that form.>",
		"Ordered steps: <preserve the user's requested steps and ordering; do not add preflight or reconnaissance steps they did not ask for>",
		"If blocked / unclear / failing: <default = stop and ask the user>",
		"Sisyphus reminder: Work patiently and sequentially. No rushing, no unrequested preflight steps, no improvising around blockers.",
		"Put this whole block, headings included, in the objective argument of propose_goal_draft. The headings are not separate arguments.",
	}
	out := []string{header, "", "Topic the user provided:", "<goal_topic>", safeTopic, "</goal_topic>", ""}
	out = append(out, commonProtocol...)
	out = append(out, "")
	if focus == "sisyphus" {
		out = append(out, sisyphusFocusItems...)
	} else {
		out = append(out, goalFocusItems...)
	}
	return strings.Join(out, "\n")
}

type proposalSummaryArgs struct {
	objective            string
	taskList             *jsObject // GoalTaskList: {tasks: [...]}
	verificationContract string
	autoContinue         bool
	auditorEnabled       bool
}

// buildProposalSummary ported from goal-draft.ts: durable proposal summary (plan §14).
func buildProposalSummary(args proposalSummaryArgs) string {
	lines := []string{"Proposed objective:", jsTrim(args.objective)}
	if args.taskList != nil {
		if tasks := draftTaskObjects(args.taskList, "tasks"); len(tasks) > 0 {
			lines = append(lines, "", "Proposed plan:")
			lines = append(lines, renderProposalPlan(tasks)...)
		}
	}
	if vc := jsTrim(args.verificationContract); vc != "" {
		lines = append(lines, "", "Verification:", vc)
	}
	on := func(b bool) string {
		if b {
			return "enabled"
		}
		return "disabled"
	}
	lines = append(lines, "", "Automatic continuation: "+on(args.autoContinue))
	lines = append(lines, "Independent auditor: "+on(args.auditorEnabled))
	return strings.Join(lines, "\n")
}

func renderProposalPlan(tasks []*jsObject) []string {
	lines := []string{}
	for i, t := range tasks {
		lines = append(lines, strconv.Itoa(i+1)+". "+gstr(t, "title"))
		for _, child := range draftTaskObjects(t, "subtasks") {
			lines = append(lines, "   - "+gstr(child, "title"))
		}
	}
	return lines
}
