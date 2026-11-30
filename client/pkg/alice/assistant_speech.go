package alice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"openquasar/client/pkg/aigateway"
	"openquasar/pkg/audiowav"
)

const (
	maxVoiceText    = 12000
	maxPhraseRunes  = 400
	maxVoicePhrases = 32
)

var errVoiceOutputLimit = errors.New("assistant voice output limit exceeded")

type assistantSpeechGateway interface {
	Stream(context.Context, aigateway.Request, func(string) error) (aigateway.Done, error)
	CheckTTS(context.Context) error
	Synthesize(context.Context, string, string) ([]byte, audiowav.Format, error)
}

func (c *Coordinator) playGatewayText(ctx context.Context, gateway AssistantGateway, profileID, phrase string) error {
	speech, ok := gateway.(assistantSpeechGateway)
	if gateway == nil || !ok {
		return errors.New("openquasar-server TTS requested but AI gateway is not configured")
	}
	if d, ok := gateway.(interface {
		TTSCapabilities(context.Context) (aigateway.TTSCapabilities, error)
	}); ok {
		ttsCaps, err := d.TTSCapabilities(ctx)
		if err != nil {
			return err
		}
		if profileID == "" && ttsCaps.DefaultProfile != "" {
			profileID = ttsCaps.DefaultProfile
		}
	} else if err := speech.CheckTTS(ctx); err != nil {
		return err
	}
	if profileID == "" {
		if d, ok := gateway.(interface {
			Discover(context.Context) (aigateway.Capabilities, error)
		}); ok {
			if caps, err := d.Discover(ctx); err == nil {
				switch {
				case caps.TTS.DefaultProfile != "":
					profileID = caps.TTS.DefaultProfile
				case caps.AI.DefaultProfile != "":
					profileID = caps.AI.DefaultProfile
				case caps.AI.Enabled && caps.AI.Chat:
					if resolved, err := assistantProfile(ctx, gateway, ""); err == nil {
						profileID = resolved.ID
					} else {
						return err
					}
				}
			}
		} else {
			if resolved, err := assistantProfile(ctx, gateway, ""); err == nil {
				profileID = resolved.ID
			}
		}
	}
	return c.playGatewayPhrase(ctx, speech, profileID, phrase)
}

func (c *Coordinator) playGatewayPhrase(ctx context.Context, speech assistantSpeechGateway, profileID, phrase string) error {
	wav, _, err := speech.Synthesize(ctx, profileID, phrase)
	if err != nil {
		return err
	}
	format, pcm, err := audiowav.PCM16(wav)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.stream == nil {
		return nil
	}
	return c.playStreamWithTrace(ctx, bytes.NewReader(pcm), fmt.Sprintf("audio/x-pcm;rate=%d;channels=%d", format.SampleRate, format.Channels))
}

func (c *Coordinator) speakAssistant(ctx context.Context, gateway AssistantGateway, profile aigateway.Profile, request aigateway.Request) (string, error) {
	speech, ok := gateway.(assistantSpeechGateway)
	if !ok || !profile.Streaming {
		return "", ErrAssistantUnavailable
	}
	if err := speech.CheckTTS(ctx); err != nil {
		return "", err
	}
	var answer strings.Builder
	chunker := phraseChunker{emit: func(phrase string) error {
		voiceTurnTraceFromContext(ctx).MarkIntentCompleted()
		return c.playGatewayPhrase(ctx, speech, profile.ID, phrase)
	}}
	_, err := speech.Stream(ctx, request, func(delta string) error {
		if answer.Len()+len(delta) > maxVoiceText {
			return errVoiceOutputLimit
		}
		answer.WriteString(delta)
		return chunker.feed(delta)
	})
	if err == nil {
		err = chunker.flush()
	}
	return answer.String(), err
}

// The SSE callback synthesizes and plays one phrase at a time. It does not read
// another event while the sink is busy, so buffering stays bounded.
type phraseChunker struct {
	emit   func(string) error
	buf    []rune
	count  int
	ticks  int
	fenced bool
}

func (c *phraseChunker) feed(delta string) error {
	for _, r := range delta {
		if r == 0x60 {
			c.ticks++
			if c.ticks == 3 {
				c.fenced = !c.fenced
				c.ticks = 0
				if c.fenced {
					if err := c.flush(); err != nil {
						return err
					}
				}
			}
			continue
		}
		c.ticks = 0
		if c.fenced {
			continue
		}
		if unicode.IsSpace(r) && phraseEnded(c.buf) {
			if err := c.flush(); err != nil {
				return err
			}
			continue
		}
		if len(c.buf) >= maxPhraseRunes {
			if err := c.flush(); err != nil {
				return err
			}
		}
		c.buf = append(c.buf, r)
	}
	return nil
}

func (c *phraseChunker) flush() error {
	phrase := strings.Trim(strings.TrimSpace(string(c.buf)), " \t\r\n#*_~>-")
	c.buf = c.buf[:0]
	if phrase == "" {
		return nil
	}
	if c.count == maxVoicePhrases {
		return errVoiceOutputLimit
	}
	c.count++
	return c.emit(phrase)
}

func phraseEnded(text []rune) bool {
	for len(text) > 0 && strings.ContainsRune("\"'»”)]*_~", text[len(text)-1]) {
		text = text[:len(text)-1]
	}
	if len(text) == 0 || !strings.ContainsRune(".!?…", text[len(text)-1]) {
		return false
	}
	fields := strings.Fields(string(text))
	last := strings.ToLower(fields[len(fields)-1])
	if strings.Contains(last, "://") || strings.HasPrefix(last, "www.") {
		return false
	}
	switch last {
	case "г.", "ул.", "им.", "рис.", "стр.", "см.", "т.д.", "т.п.", "etc.", "e.g.", "i.e.", "dr.", "mr.", "mrs.", "ms.", "prof.", "vs.":
		return false
	}
	if text[len(text)-1] == '.' {
		prefix := []rune(strings.TrimLeft(last, "«\"("))
		return len(prefix) != 2 || !unicode.IsLetter(prefix[0])
	}
	return true
}
