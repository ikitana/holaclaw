package googlechat

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/oklog/ulid/v2"

	"holaclaw/internal/channel"
	"holaclaw/internal/event"
)

// choiceShape is what an approval choice may look like ("once", "deny", ...).
// The button parameters come back in an event, so they are checked here and
// core decides whether the choice is valid.
var choiceShape = regexp.MustCompile(`^[a-z_]{1,32}$`)

// PromptApproval posts the request as text with a card holding one button per
// choice. A press arrives as CARD_CLICKED through Pub/Sub.
func (a *Adapter) PromptApproval(ctx context.Context, target event.Origin, approvalID event.ID, text string, choices []string) error {
	if err := checkTarget(target); err != nil {
		return err
	}
	chunks := chunkText(markdownToChat(text), maxTextChars)
	if len(chunks) == 0 {
		chunks = []string{"Approval required."}
	}
	buttons := make([]any, 0, len(choices))
	for _, c := range choices {
		buttons = append(buttons, map[string]any{
			"text": c,
			"onClick": map[string]any{"action": map[string]any{
				"function": approvalFunction,
				"parameters": []wireParam{
					{Key: "approval_id", Value: string(approvalID)},
					{Key: "choice", Value: c},
				},
			}},
		})
	}
	card := map[string]any{
		"cardId": "approval-" + string(approvalID),
		"card": map[string]any{"sections": []any{
			map[string]any{"widgets": []any{map[string]any{"buttonList": map[string]any{"buttons": buttons}}}},
		}},
	}
	for i, chunk := range chunks {
		msg := chatMessage{Text: chunk}
		if i == len(chunks)-1 {
			msg.CardsV2 = []any{card}
		}
		if _, err := a.createMessage(ctx, target, msg); err != nil {
			return err
		}
	}
	return nil
}

// handleCardClick resolves an approval button press. The presser is the
// event's authenticated user; the button parameters only name the approval
// and the choice, and are checked for shape.
//
// When OnApproval accepts the press, the card is rewritten without its
// buttons to record the outcome; an approval already settled loses its
// buttons too. A refused press leaves the card as it is, so a requester can
// still answer it, and tells the presser who they are.
func (a *Adapter) handleCardClick(ctx context.Context, ev *wireEvent) {
	fn, params := clickParams(ev)
	if fn != approvalFunction {
		a.log.Info("googlechat card click ignored", "reason", "unknown function")
		return
	}
	id, choice := params["approval_id"], params["choice"]
	if _, err := ulid.ParseStrict(id); err != nil || !choiceShape.MatchString(choice) {
		a.log.Warn("googlechat card click ignored", "reason", "malformed parameters")
		return
	}
	if ev.User == nil || ev.User.Name == "" || ev.User.Type == "BOT" {
		a.log.Warn("googlechat card click ignored", "reason", "no human presser")
		return
	}
	// A redelivered click is the same press.
	key := "click:" + id + "|" + ev.User.Name + "|" + choice
	if a.seen.has(key) {
		return
	}
	a.seen.add(key)
	out := channel.ApprovalRefused
	if a.opt.OnApproval != nil {
		out = a.opt.OnApproval(ctx, event.ID(id), choice, aliases(ev.User))
	}
	switch out {
	case channel.ApprovalAccepted:
		a.settle(ctx, ev, decision(ev.User, choice))
	case channel.ApprovalSettled:
		a.settle(ctx, ev, "Already answered.")
	default:
		a.refuse(ctx, ev, event.ID(id))
	}
}

// refuse tells the presser, in a private message next to the card, that they
// can't answer the approval and who can.
func (a *Adapter) refuse(ctx context.Context, ev *wireEvent, id event.ID) {
	if ev.Space == nil {
		return
	}
	target := event.Origin{Conversation: ev.Space.Name}
	if ev.Message != nil && ev.Message.Thread != nil {
		target.Thread = ev.Message.Thread.Name
	}
	if err := checkTarget(target); err != nil {
		a.log.Warn("googlechat approval refusal not sent", "error", describe(err))
		return
	}
	var names []string
	if a.opt.Approvers != nil {
		names = a.opt.Approvers(ctx, id)
	}
	msg := chatMessage{Text: defuse(channel.ApprovalRefusal(names)), Viewer: &viewer{Name: ev.User.Name}}
	if _, err := a.createMessage(ctx, target, msg); err != nil {
		a.log.Warn("googlechat approval refusal not sent", "error", describe(err))
	}
}

// clickParams reads the pressed function and its parameters, from action
// (Chat apps) or common (the same data in the add-on layout).
func clickParams(ev *wireEvent) (string, map[string]string) {
	params := map[string]string{}
	fn := ""
	if ev.Common != nil {
		fn = ev.Common.InvokedFunction
		for k, v := range ev.Common.Parameters {
			params[k] = v
		}
	}
	if ev.Action != nil {
		if ev.Action.ActionMethodName != "" {
			fn = ev.Action.ActionMethodName
		}
		for _, p := range ev.Action.Parameters {
			params[p.Key] = p.Value
		}
	}
	return fn, params
}

// decision is the accepted outcome as the card records it.
func decision(u *wireUser, choice string) string {
	who := strings.TrimSpace(u.DisplayName)
	if who == "" {
		who = u.Name
	}
	who = defuse(strings.NewReplacer("*", "", "_", "", "~", "", "`", "").Replace(who))
	if choice == "deny" {
		return "Denied by " + who
	}
	return "Approved (" + choice + ") by " + who
}

// settle removes the buttons and appends the outcome to the message text.
func (a *Adapter) settle(ctx context.Context, ev *wireEvent, outcome string) {
	if ev.Message == nil || !messageShape.MatchString(ev.Message.Name) {
		return
	}
	text := strings.TrimSpace(ev.Message.Text)
	if text != "" {
		text += "\n\n"
	}
	text += "_" + outcome + "_"
	u := a.chat + "/v1/" + ev.Message.Name + "?" + url.Values{"updateMask": {"text,cardsV2"}}.Encode()
	// cardsV2 must be sent empty to clear the card, so it is not omitempty here.
	body := map[string]any{"text": text, "cardsV2": []any{}}
	if err := a.call(ctx, request{op: "messages.patch", method: http.MethodPatch,
		url: func(string) string { return u }, body: body}, nil); err != nil {
		a.log.Warn("googlechat card update failed", "error", describe(err))
	}
}
