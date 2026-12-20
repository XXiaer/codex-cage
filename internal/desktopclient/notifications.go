package desktopclient

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
)

const NotificationPreferenceFile = "notifications.json"

type NotificationPreferences struct {
	TurnCompletion string `json:"turn_completion"`
	Approval       string `json:"approval"`
	Sound          bool   `json:"sound"`
}

// Notifications stay off until the user enables them in Settings, so a fresh
// install never triggers a system permission prompt. A saved file is an
// explicit choice and is always honored as written.
func defaultNotificationPreferences() NotificationPreferences {
	return NotificationPreferences{
		TurnCompletion: "off",
		Approval:       "off",
		Sound:          true,
	}
}

func validNotificationMode(mode string) bool {
	return mode == "unfocused" || mode == "always" || mode == "off"
}

func LoadNotificationPreferences(profile string) NotificationPreferences {
	pref := defaultNotificationPreferences()
	data, err := os.ReadFile(filepath.Join(profile, NotificationPreferenceFile))
	if err != nil {
		return pref
	}
	if json.Unmarshal(data, &pref) != nil {
		return defaultNotificationPreferences()
	}
	if !validNotificationMode(pref.TurnCompletion) {
		pref.TurnCompletion = "off"
	}
	if !validNotificationMode(pref.Approval) {
		pref.Approval = "off"
	}
	return pref
}

func (s *Endpoint) notificationProfileDir() string {
	if s.AppUpdateConfigPath != "" {
		return filepath.Dir(s.AppUpdateConfigPath)
	}
	return s.Profile
}

func (s *Endpoint) NotificationPreferences(w http.ResponseWriter, r *http.Request) {
	profile := s.notificationProfileDir()
	path := filepath.Join(profile, NotificationPreferenceFile)
	if r.Method == http.MethodPost {
		pref := LoadNotificationPreferences(profile)
		if !ReadJSON(w, r, &pref, 2048) {
			return
		}
		if !validNotificationMode(pref.TurnCompletion) || !validNotificationMode(pref.Approval) {
			http.Error(w, "请选择有效的通知方式。", http.StatusBadRequest)
			return
		}
		if err := WritePrivate(path, pref); err != nil {
			http.Error(w, "无法保存通知设置，请重试。", http.StatusInternalServerError)
			return
		}
		JSONReply(w, pref)
		return
	}
	JSONReply(w, LoadNotificationPreferences(profile))
}
