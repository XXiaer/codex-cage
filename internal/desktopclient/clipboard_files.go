package desktopclient

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/clipboardfiles"
	"github.com/Lee-xeo/Claude-Cage/internal/transfermeta"
)

func WriteClipboardArchive(output io.Writer, paths []string, options ...transfermeta.Options) error {
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		err := clipboardfiles.Write(writer, paths)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	err := transfermeta.SanitizeArchive(output, reader, options...)
	_ = reader.CloseWithError(err)
	return errors.Join(err, <-done)
}

// A tar EOF only ends the archive, not the guest process. Drain the HTTP body
// before checking the producer's completion trailer or publishing local paths.
func ReceiveClipboardArchive(response *http.Response, cache clipboardfiles.CacheStore) (clipboardfiles.CachedSelection, error) {
	selection, err := cache.Read(response.Body)
	if err == nil {
		_, err = io.Copy(io.Discard, response.Body)
	}
	if err == nil && response.Trailer.Get("X-Cage-Clipboard-Status") != "ok" {
		err = errors.New("剪贴板文件传递中断，请重新复制")
	}
	if err != nil {
		if selection.ID != "" {
			_ = cache.Release(selection.ID)
		}
		return clipboardfiles.CachedSelection{}, err
	}
	return selection, nil
}

// Native helpers stream bytes directly, keeping host paths out of the WebView.
func (ft NativeFiles) ClipboardFiles(operation string, args []string) (map[string]any, error) {
	cache, err := clipboardfiles.UserCacheStore()
	if err != nil {
		return nil, err
	}
	if operation == "cache" && len(args) == 1 {
		var request clipboardfiles.CacheRequest
		if json.Unmarshal([]byte(args[0]), &request) != nil {
			return nil, errors.New("剪贴板缓存请求无效")
		}
		return cache.Control(request)
	}
	client, _, err := ft.open()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	client.HTTP.Timeout = 30 * time.Minute
	path := client.Origin + "/api/clipboard/files"
	var body io.Reader
	method := "POST"
	if (operation == "receive" || operation == "release") && len(args) == 1 && BrowserFileID.MatchString(args[0]) {
		path += "/" + args[0]
		method = "GET"
		if operation == "release" {
			method = http.MethodDelete
			client.HTTP.Timeout = 5 * time.Second
		}
	} else if operation == "send" {
		var settings struct {
			Allow bool `json:"transfer_allow_unclean"`
		}
		code, err := client.Call("GET", "/api/settings", nil, &settings)
		if err != nil || code != http.StatusOK {
			return nil, errors.New("无法确认文件元数据传递设置")
		}
		reader, writer := io.Pipe()
		defer reader.Close()
		body = reader
		go func() {
			writer.CloseWithError(WriteClipboardArchive(writer, args, transfermeta.Options{AllowUnclean: settings.Allow}))
		}()
	} else {
		return nil, errors.New("剪贴板文件操作无效")
	}
	request, err := http.NewRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Origin", client.Origin)
	request.Header.Set("Content-Type", "application/x-tar")
	response, err := client.HTTP.Do(request)
	if err != nil {
		return nil, errors.New("剪贴板文件传递中断，请重新复制")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("剪贴板文件传递失败，请重新复制")
	}
	if method == "GET" {
		selection, err := ReceiveClipboardArchive(response, cache)
		if err != nil {
			return nil, err
		}
		return map[string]any{"paths": selection.Paths, "cache_id": selection.ID}, nil
	}
	var result map[string]any
	err = json.NewDecoder(io.LimitReader(response.Body, 65537)).Decode(&result)
	return result, err
}
