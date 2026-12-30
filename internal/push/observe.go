package push

import (
	"net/http"
	"strings"
	"sync"

	"github.com/wjzhangq/dpull/internal/progress"
)

// observer watches the registry responses remote produces to learn how each
// layer reached the target: already there (HEAD 200), mounted from another
// repository (POST ?mount= 201) or uploaded (PUT ?digest= 201).
type observer struct {
	inner   http.RoundTripper
	layers  map[string]bool
	tracker progress.Tracker

	mu                        sync.Mutex
	pushed, existing, mounted map[string]bool
}

func newObserver(inner http.RoundTripper, layers map[string]bool, tracker progress.Tracker) *observer {
	return &observer{
		inner:    inner,
		layers:   layers,
		tracker:  tracker,
		pushed:   map[string]bool{},
		existing: map[string]bool{},
		mounted:  map[string]bool{},
	}
}

func (o *observer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := o.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	switch {
	case req.Method == http.MethodHead && resp.StatusCode == http.StatusOK:
		if i := strings.LastIndex(req.URL.Path, "/blobs/"); i >= 0 {
			o.record(o.existing, req.URL.Path[i+len("/blobs/"):])
		}
	case req.Method == http.MethodPost && resp.StatusCode == http.StatusCreated:
		if d := req.URL.Query().Get("mount"); d != "" {
			o.record(o.mounted, d)
		}
	case req.Method == http.MethodPut && resp.StatusCode == http.StatusCreated:
		if d := req.URL.Query().Get("digest"); d != "" && strings.Contains(req.URL.Path, "/blobs/uploads/") {
			o.record(o.pushed, d)
		}
	}
	return resp, nil
}

func (o *observer) record(set map[string]bool, digest string) {
	if !o.layers[digest] {
		return
	}
	o.mu.Lock()
	done := o.pushed[digest] || o.existing[digest] || o.mounted[digest]
	set[digest] = true
	o.mu.Unlock()
	if !done {
		o.tracker.CompleteBlob(digest)
	}
}

// finish runs after a successful push. A layer neither uploaded nor
// mounted was already on the target, also when remote skipped its whole
// image because the manifest was there and so never checked the layer.
func (o *observer) finish() (pushed, existing, mounted int) {
	o.mu.Lock()
	var unseen []string
	for d := range o.layers {
		switch {
		case o.pushed[d]:
			pushed++
		case o.mounted[d]:
			mounted++
		default:
			if !o.existing[d] {
				unseen = append(unseen, d)
			}
			existing++
		}
	}
	o.mu.Unlock()
	for _, d := range unseen {
		o.tracker.CompleteBlob(d)
	}
	return
}
