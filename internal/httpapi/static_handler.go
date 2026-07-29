package httpapi

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

var errStaticUnavailable = errors.New("static web bundle unavailable")

type spaHandler struct {
	assets map[string]staticAsset
	index  staticAsset
}

type staticAsset struct {
	name     string
	content  []byte
	modified time.Time
}

// NewSPAHandler serves a built Vue directory and fails construction unless a
// regular index.html is present. Assets are read only from the provided root.
func NewSPAHandler(root string) (http.Handler, error) {
	return newSPAHandler(root, os.OpenRoot)
}

func newSPAHandler(root string, openRoot func(string) (*os.Root, error)) (http.Handler, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errStaticUnavailable
	}
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&fs.ModeSymlink != 0 {
		return nil, errStaticUnavailable
	}
	rootHandle, err := openRoot(root)
	if err != nil {
		return nil, errStaticUnavailable
	}
	defer rootHandle.Close()
	openedInfo, err := rootHandle.Stat(".")
	if err != nil || !os.SameFile(rootInfo, openedInfo) {
		return nil, errStaticUnavailable
	}
	assets := make(map[string]staticAsset)
	err = fs.WalkDir(rootHandle.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.Type()&fs.ModeSymlink != 0 {
			return errStaticUnavailable
		}
		if name == "." || entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errStaticUnavailable
		}
		content, err := fs.ReadFile(rootHandle.FS(), name)
		if err != nil {
			return errStaticUnavailable
		}
		assets[name] = staticAsset{name: path.Base(name), content: content, modified: info.ModTime()}
		return nil
	})
	if err != nil {
		return nil, errStaticUnavailable
	}
	index, ok := assets["index.html"]
	if !ok {
		return nil, errStaticUnavailable
	}
	return spaHandler{assets: assets, index: index}, nil
}

func (h spaHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		response.Header().Set("Allow", "GET, HEAD")
		http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := staticPath(request.URL.Path)
	if !ok {
		http.NotFound(response, request)
		return
	}
	if name == "" {
		h.serve(response, request, h.index)
		return
	}
	if asset, ok := h.assets[name]; ok {
		h.serve(response, request, asset)
		return
	}
	if path.Ext(name) != "" {
		http.NotFound(response, request)
		return
	}
	h.serve(response, request, h.index)
}

func (h spaHandler) serve(response http.ResponseWriter, request *http.Request, asset staticAsset) {
	http.ServeContent(response, request, asset.name, asset.modified, bytes.NewReader(asset.content))
}

func staticPath(requestPath string) (string, bool) {
	if strings.ContainsAny(requestPath, "\\\x00") {
		return "", false
	}
	trimmed := strings.TrimPrefix(requestPath, "/")
	for _, segment := range strings.Split(trimmed, "/") {
		if segment == ".." || segment == "." {
			return "", false
		}
	}
	if trimmed == "" {
		return "", true
	}
	if !fs.ValidPath(trimmed) {
		return "", false
	}
	return trimmed, true
}
