package alice

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"openquasar/client/adapters"
	"openquasar/client/pkg/aigateway"
)

type AssistantMode string

const (
	OriginalAlice AssistantMode = "original_alice"
	CustomAI      AssistantMode = "custom_ai"
	Hybrid        AssistantMode = "hybrid"
	LocalCommands AssistantMode = "local_commands"
)

var (
	ErrAssistantUnavailable = errors.New("assistant route unavailable")
	ErrLocalCommandUnknown  = errors.New("local command not recognized")
)

type AssistantPolicy struct {
	Mode          AssistantMode
	Profile       string
	Timeout       time.Duration
	KeepSession   bool
	FallbackAlice bool
	Speak         bool
}

type AssistantGateway interface {
	CheckAvailable(context.Context) (aigateway.Capabilities, error)
	Profile(context.Context, string) (aigateway.Profile, error)
	Chat(context.Context, aigateway.Request) (aigateway.Completion, error)
}

type assistantTurn struct{ cancel context.CancelFunc }

type PluginCommands interface {
	HandleCommand(context.Context, string, json.RawMessage) (json.RawMessage, bool, error)
}

func (c *Coordinator) ConfigureAssistant(gateway AssistantGateway, plugins PluginCommands, aliases map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.assistantGateway = gateway
	c.assistantPlugins = plugins
	c.assistantAliases = make(map[string]string, len(aliases))
	for phrase, command := range aliases {
		c.assistantAliases[phrase] = command
	}
}

func (c *Coordinator) SetAssistantPolicy(policy AssistantPolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.assistantPolicy == policy {
		return
	}
	c.assistantPolicy = policy
	c.assistantSession = ""
	c.cancelAssistantLocked()
	if c.voiceCancel != nil {
		c.voiceCancel()
	}
}

// AssistantPolicy returns the currently active assistant routing policy.
func (c *Coordinator) AssistantPolicy() AssistantPolicy {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.assistantPolicy
}

func (c *Coordinator) cancelAssistantLocked() {
	if c.assistantTurn != nil {
		c.assistantTurn.cancel()
	}
}

func (c *Coordinator) CancelAssistant() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelAssistantLocked()
	if c.voiceCancel != nil {
		c.voiceCancel()
	}
	c.cancelTTSLocked(context.Canceled)
}

var profileID = regexp.MustCompile(`^[a-zA-Z0-9_.-]{0,128}$`)

func ValidAssistantProfile(id string) bool {
	return profileID.MatchString(id) && id != "." && id != ".."
}

// Ask is shared by explicit text input and the separate-ASR voice path.
func (c *Coordinator) Ask(ctx context.Context, text string) (string, error) {
	return c.ask(ctx, text, false)
}

func (c *Coordinator) ask(ctx context.Context, text string, voice bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !utf8.ValidString(text) || len(text) > 8192 || strings.TrimSpace(text) == "" {
		return "", errors.New("invalid assistant input")
	}
	phrase := normalizePhrase(text)
	c.mu.Lock()
	policy, gateway, addon, player := c.assistantPolicy, c.assistantGateway, c.spotify, c.media
	pluginRouter, pluginCommand := c.assistantPlugins, c.assistantAliases[phrase]
	smartHomeHandler, skillHandler := c.smartHomeHandler, c.skillHandler
	closed, original, timers := c.closed, c.client != nil, c.timers
	c.mu.Unlock()
	if closed {
		return "", ErrAssistantUnavailable
	}
	if phrase == "стоп" || phrase == "отмена" || phrase == "отмени запрос" {
		if timers != nil && timers.IsRinging() {
			timers.StopRinging()
		}
		stoppedMedia := phrase == "стоп" && player != nil && player.StopIfActive()
		c.CancelAssistant()
		if phrase == "стоп" && !stoppedMedia && !c.execPlaybackAction(adapters.AddonActionStop) {
			_ = c.audio.Stop()
		}
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return "Остановлено", nil
	}
	isOriginal := policy.Mode == "" || policy.Mode == OriginalAlice
	c.mu.Lock()
	hasLastReply := c.lastReply != "" && c.lastReply != "(директива выполнена)"
	c.mu.Unlock()
	if repeatPattern.MatchString(phrase) && (isOriginal || policy.Mode == LocalCommands || hasLastReply) {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return c.repeatLastReply(ctx)
	}
	if addon != nil {
		action, query, explicit := addon.RouteUserQuery(text)
		if c.execPlaybackAction(action) {
			voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
			return "(директива выполнена)", nil
		}
		if policy.Mode == Hybrid && explicit && query != "" {
			voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
			return "(директива выполнена)", addon.PlayQuery(ctx, query)
		}
	}
	if reply, handled := c.handleLocalVoiceCommand(text); handled {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		c.deliverLocalReply(ctx, text, reply, voice, isOriginal, policy)
		return reply, nil
	}
	if pluginRouter != nil && pluginCommand != "" {
		resRaw, handled, err := pluginRouter.HandleCommand(ctx, pluginCommand, json.RawMessage("{}"))
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		if !handled && err == nil {
			err = ErrLocalCommandUnknown
		}
		reply := "(директива выполнена)"
		if err == nil {
			if msg := extractPluginSpeechReply(resRaw); msg != "" {
				reply = msg
			}
		}
		if voice && ctx.Err() == nil && c.stream != nil {
			c.mu.Lock()
			ttsMode := c.ttsProvider
			c.mu.Unlock()
			if err != nil {
				_ = c.playEarconWithTrace(ctx, "error")
			} else if reply != "(директива выполнена)" && (ttsMode == "openquasar-server" || ttsMode == "speechkit" || policy.Speak) {
				if synthErr := c.synthesizeAndPlay(ctx, reply); synthErr != nil && ctx.Err() == nil {
					_ = c.playEarconWithTrace(ctx, "activation")
				}
			} else {
				_ = c.playEarconWithTrace(ctx, "activation")
			}
		}
		if err == nil && reply != "(директива выполнена)" {
			c.mu.Lock()
			c.lastUserQuery = text
			c.lastReply = reply
			c.mu.Unlock()
		}
		return reply, err
	}
	if smartHomeHandler != nil {
		if reply, handled, shErr := smartHomeHandler.HandleVoiceQuery(ctx, text); handled {
			voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
			if shErr == nil {
				c.deliverLocalReply(ctx, text, reply, voice, isOriginal, policy)
			}
			return reply, shErr
		}
	}
	if skillHandler != nil {
		if reply, handled, serr := skillHandler.HandleVoiceQuery(ctx, text); handled {
			voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
			if serr == nil {
				c.deliverLocalReply(ctx, text, reply, voice, isOriginal, policy)
			}
			return reply, serr
		}
	}
	switch policy.Mode {
	case "", OriginalAlice:
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return c.askOriginal(ctx, text, true)
	case LocalCommands:
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return "", ErrLocalCommandUnknown
	case CustomAI, Hybrid:
	default:
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return "", ErrAssistantUnavailable
	}
	if gateway == nil {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return "", ErrAssistantUnavailable
	}
	ctx, session, finish, err := c.beginAssistantTurn(ctx, policy)
	if err != nil {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return "", err
	}
	defer finish()
	profile, err := assistantProfile(ctx, gateway, policy.Profile)
	var reply string
	if err == nil {
		input := aigateway.Request{ProfileID: profile.ID, SessionID: session,
			Messages: []aigateway.Message{{Role: "user", Content: text}}}
		if voice && policy.Speak {
			reply, err = c.speakAssistant(ctx, gateway, profile, input)
			voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
			if err == nil && reply != "" {
				c.mu.Lock()
				c.lastUserQuery = text
				c.lastReply = reply
				c.mu.Unlock()
			}
			return reply, err
		}
		answer, requestErr := gateway.Chat(ctx, input)
		reply, err = answer.Content, requestErr
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
	} else {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil && policy.FallbackAlice && original {
		return c.askOriginal(ctx, text, false)
	}
	if err == nil && reply != "" {
		c.mu.Lock()
		c.lastUserQuery = text
		c.lastReply = reply
		c.mu.Unlock()
	}
	return reply, err
}

func (c *Coordinator) deliverLocalReply(ctx context.Context, text, reply string, voice, isOriginal bool, policy AssistantPolicy) {
	c.mu.Lock()
	c.lastUserQuery = text
	c.lastReply = reply
	ttsMode := c.ttsProvider
	ipcSrv := c.ipc
	c.mu.Unlock()
	if ipcSrv != nil {
		ipcSrv.BroadcastText(reply)
	}
	if ttsMode == "earcon" || isOriginal || (voice && (policy.Speak || ttsMode == "openquasar-server" || ttsMode == "speechkit")) {
		if err := c.synthesizeAndPlay(ctx, reply); err != nil && voice && ctx.Err() == nil && c.stream != nil {
			c.lg.Printf("[alice] local reply TTS unavailable, playing earcon: %v", err)
			_ = c.playEarconWithTrace(ctx, "activation")
		}
	} else if voice && ttsMode != "none" && ctx.Err() == nil && c.stream != nil {
		_ = c.playEarconWithTrace(ctx, "activation")
	}
}

func extractPluginSpeechReply(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var payload struct {
		Reply   string `json:"reply"`
		Message string `json:"message"`
		Speech  string `json:"speech"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	for _, s := range []string{payload.Speech, payload.Reply, payload.Message} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (c *Coordinator) beginAssistantTurn(parent context.Context, policy AssistantPolicy) (context.Context, string, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.assistantPolicy != policy {
		return nil, "", nil, ErrAssistantUnavailable
	}
	c.cancelAssistantLocked()
	timeout := policy.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	turn := &assistantTurn{cancel: cancel}
	c.assistantTurn = turn
	if policy.KeepSession && c.assistantSession == "" {
		c.assistantSession = aigateway.NewSessionID()
	}
	return ctx, c.assistantSession, func() {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.assistantTurn == turn {
			c.assistantTurn = nil
		}
	}, nil
}

func assistantProfile(ctx context.Context, gateway AssistantGateway, profile string) (aigateway.Profile, error) {
	caps, err := gateway.CheckAvailable(ctx)
	if err != nil {
		return aigateway.Profile{}, err
	}
	if profile == "" {
		profile = caps.AI.DefaultProfile
	}
	if profile == "" {
		return aigateway.Profile{}, ErrAssistantUnavailable
	}
	selected, err := gateway.Profile(ctx, profile)
	if err == nil && selected.ID != profile {
		err = aigateway.ErrInvalidResponse
	}
	return selected, err
}
