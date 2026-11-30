package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"openquasar/client/pkg/aigateway"
	"openquasar/client/pkg/clientconf"
)

// runAIText is an explicit text-only path. It does not construct the daemon or open a HAL.
func runAIText(ctx context.Context, args []string, in io.Reader, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("ai-text", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	config := flags.String("config", "", "YAML с device_id и токеном регистрации OpenQuasar")
	endpoint := flags.String("endpoint", "", "HTTPS URL OpenQuasar Server или HTTP на loopback")
	profile := flags.String("profile", "", "ID профиля AI Gateway")
	session := flags.String("session", "", "ID сессии, пусто для новой сессии")
	wavOut := flags.String("wav-out", "", "Сохранить синтезированный ответ в новый WAV-файл, без воспроизведения")
	timeout := flags.Duration("timeout", 45*time.Second, "Ограничение времени всего запроса")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *config == "" || *endpoint == "" || flags.NArg() != 0 || *timeout <= 0 || *timeout > 2*time.Minute {
		return errors.New("ai-text requires -config and -endpoint, reads text from stdin and accepts a timeout up to two minutes")
	}
	cfg, err := clientconf.Load(*config)
	if err != nil {
		return errors.New("could not read AI device configuration")
	}
	ai, err := aigateway.New(aigateway.Config{BaseURL: *endpoint, DeviceID: cfg.DeviceID, Token: cfg.Token, Timeout: *timeout})
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(in, 8193))
	if err != nil {
		return err
	}
	prompt := strings.TrimSpace(string(raw))
	if len(raw) > 8192 || !utf8.Valid(raw) || prompt == "" {
		return errors.New("ai-text requires between 1 and 8192 bytes of UTF-8 text")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	caps, err := ai.CheckAvailable(ctx)
	if err != nil {
		return err
	}
	if !caps.AI.Streaming {
		return errors.New("AI Gateway does not announce streaming")
	}
	selectedProfile := *profile
	if selectedProfile == "" {
		selectedProfile = caps.AI.DefaultProfile
	}
	if *wavOut != "" && (!caps.TTS.ServerConfigured || selectedProfile == "") {
		return errors.New("WAV output requires a configured TTS service and a profile")
	}
	var response strings.Builder
	_, err = ai.Stream(ctx, aigateway.Request{ProfileID: selectedProfile, SessionID: *session, Messages: []aigateway.Message{
		{Role: "user", Content: prompt},
	}}, func(delta string) error {
		if *wavOut != "" {
			if response.Len()+len(delta) > 12000 {
				return errors.New("AI response too large for TTS")
			}
			response.WriteString(delta)
		}
		_, err := io.WriteString(out, delta)
		return err
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out); err != nil {
		return err
	}
	if *wavOut == "" {
		return nil
	}
	audio, _, err := ai.Synthesize(ctx, selectedProfile, response.String())
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*wavOut, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(audio)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(*wavOut)
		return err
	}
	return nil
}
