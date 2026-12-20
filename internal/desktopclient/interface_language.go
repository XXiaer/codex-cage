package desktopclient

import (
	"net/http"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/uilocale"
)

func (s *Endpoint) InterfaceLanguage(w http.ResponseWriter, r *http.Request) {
	profile := s.Profile
	if s.AppUpdateConfigPath != "" {
		profile = filepath.Dir(s.AppUpdateConfigPath)
	}
	path := filepath.Join(profile, uilocale.PreferenceFile)
	var pref uilocale.Preference
	if r.Method == http.MethodPost {
		if !ReadJSON(w, r, &pref, 1024) {
			return
		}
		if !uilocale.Valid(pref.Language) {
			http.Error(w, "请选择支持的界面语言。", http.StatusBadRequest)
			return
		}
		if err := WritePrivate(path, pref); err != nil {
			http.Error(w, "无法保存界面语言，请重试。", http.StatusInternalServerError)
			return
		}
	} else {
		pref = uilocale.Load(profile)
	}
	system := uilocale.Host()
	JSONReply(w, struct {
		uilocale.Preference
		Active string `json:"active"`
		System string `json:"system"`
	}{pref, pref.Active(system), system})
}
