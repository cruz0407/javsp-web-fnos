package artwork

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
)

// FFmpegMode supplies the current preference to newly spawned task sidecars.
func (s *Service) FFmpegMode() string { return s.ffmpeg.CurrentMode() }

func (s *Service) readPolicy() (map[string]json.RawMessage, string, error) {
	b, err := os.ReadFile(s.ffmpegSettingsFile())
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]json.RawMessage), "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var record map[string]json.RawMessage
	var raw string
	if json.Unmarshal(b, &record) != nil || json.Unmarshal(record["mode"], &raw) != nil || strings.TrimSpace(raw) == "" || (record["schema"] != nil && string(record["schema"]) != "1") {
		return nil, "", errors.New("invalid ffmpeg policy")
	}
	mode, err := s.ffmpeg.NormalizeMode(raw)
	return record, mode, err
}

func (s *Service) loadPolicy() {
	_, mode, err := s.readPolicy()
	if err != nil {
		log.Print("FFmpeg settings unreadable or unsupported; preserving file and using fallback")
		s.policyWarning = true
	} else if mode != "" {
		_ = s.ffmpeg.SetMode(&mode)
		return
	}
	_ = s.ffmpeg.SetMode(nil)
}

// Caller holds policyMu through publication and response snapshot.
func (s *Service) saveFFmpegSettings(mode string) error {
	record, _, err := s.readPolicy()
	if err != nil {
		s.policyWarning = true
		return err
	}
	record["mode"], _ = json.Marshal(mode)
	record["updated_at"], _ = json.Marshal(nowISO())
	b, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWriteBytes(s.ffmpegSettingsFile(), b, ".ffmpeg-settings-", ""); err != nil {
		return err
	}
	s.policyWarning = false
	return s.ffmpeg.SetMode(&mode)
}
