package desktopclient

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
)

func ServeSavedDownloads(w http.ResponseWriter, profile string) {
	entries, err := os.ReadDir(filepath.Join(profile, "browser-downloads"))
	if err != nil && !os.IsNotExist(err) {
		http.Error(w, "无法读取已保存的位置", 500)
		return
	}
	records := []SavedDownload{}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != 41 {
			continue
		}
		if saved, err := ReadSavedDownload(profile, name[:36]); err == nil {
			records = append(records, saved)
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].SavedAt.After(records[j].SavedAt) })
	if len(records) > 100 {
		records = records[:100]
	}
	JSONReply(w, records)
}
