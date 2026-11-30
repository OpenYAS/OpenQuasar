package aigateway

import (
	"context"
	"io"
	"mime"
	"net/http"

	"openquasar/pkg/audiowav"
)

// TTSCapabilities describes the server's TTS endpoint capabilities.
type TTSCapabilities struct {
	Synthesize     bool     `json:"synthesize"`
	Formats        []string `json:"formats,omitempty"`
	Streaming      bool     `json:"streaming,omitempty"`
	Model          string   `json:"model,omitempty"`
	Voice          string   `json:"voice,omitempty"`
	DefaultProfile string   `json:"default_profile,omitempty"`
}

func (c *Client) TTSCapabilities(ctx context.Context) (TTSCapabilities, error) {
	var caps TTSCapabilities
	if err := c.json(ctx, http.MethodGet, "/tts/capabilities", nil, &caps, true); err != nil {
		return TTSCapabilities{}, err
	}
	if !caps.Synthesize {
		return TTSCapabilities{}, ErrDisabled
	}
	return caps, nil
}

func (c *Client) CheckTTS(ctx context.Context) error {
	_, err := c.TTSCapabilities(ctx)
	return err
}

func (c *Client) Synthesize(ctx context.Context, profile, text string) ([]byte, audiowav.Format, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	payload := struct {
		Profile string `json:"profile_id"`
		Text    string `json:"text"`
	}{profile, text}
	response, err := c.request(ctx, http.MethodPost, "/tts/synthesize", payload, "audio/wav", true)
	if err != nil {
		return nil, audiowav.Format{}, err
	}
	defer response.Body.Close()
	if media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type")); media != "audio/wav" {
		return nil, audiowav.Format{}, ErrInvalidResponse
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, audiowav.MaxBytes+1))
	if err != nil {
		return nil, audiowav.Format{}, err
	}
	format, err := audiowav.Parse(raw)
	if err != nil {
		return nil, audiowav.Format{}, err
	}
	return raw, format, nil
}
