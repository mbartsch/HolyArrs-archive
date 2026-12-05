package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type handlerTransport http.HandlerFunc

func (transport handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	response := httptest.NewRecorder()
	transport(response, req)
	return response.Result(), nil
}

const testArchiveURL = "https://archive.org"

func TestSearchDownloadAndReload(t *testing.T) {
	var firstTrack, secondTrack atomic.Int32
	archive := &http.Client{Transport: handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/advancedsearch.php":
			if !strings.Contains(r.URL.Query().Get("q"), `creator:"Beethoven"`) {
				t.Error("artist missing from search")
			}
			fmt.Fprint(w, `{"response":{"numFound":2,"docs":[{"identifier":"concert"},{"identifier":"unlicensed"}]}}`)
		case "/metadata/concert":
			fmt.Fprint(w, `{"metadata":{"title":"Live Beethoven","mediatype":"audio","licenseurl":"https://creativecommons.org/licenses/by/4.0/"},"files":[{"name":"Music/01 Sonata.flac","size":"4","source":"original"},{"name":"Music/02 Sonata.flac","size":"4","source":"original"},{"name":"Music/01 Sonata.mp3","size":"3","source":"derivative","original":"Music/01 Sonata.flac"},{"name":"../escape.flac","size":"4","source":"original"},{"name":"private.flac","size":"4","source":"original","private":"true"}]}`)
		case "/metadata/unlicensed":
			fmt.Fprint(w, `{"metadata":{"mediatype":"audio"},"files":[{"name":"01 Sonata.flac","size":"4","source":"original"}]}`)
		case "/download/concert/Music/01 Sonata.flac":
			firstTrack.Add(1)
			fmt.Fprint(w, "fLaC")
		case "/download/concert/Music/02 Sonata.flac":
			if secondTrack.Add(1) == 1 {
				http.Error(w, "try again", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, "FLAC")
		default:
			t.Errorf("unexpected request %q", r.URL.Path)
			http.NotFound(w, r)
		}
	})}
	t.Setenv("HOLYARRS_PLUGIN_TARGET", testArchiveURL)
	t.Setenv("HOLYARRS_PLUGIN_TOKEN", "test-token")
	t.Setenv("HOLYARRS_PLUGIN_DATA", t.TempDir())
	t.Setenv("HOLYARRS_PLUGIN_FOLDER_DOWNLOADS", t.TempDir())

	p, err := configured(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer p.data.Close()
	defer p.downloads.Close()
	p.archive = archiveClient{base: testArchiveURL, client: archive}
	call := func(op string, input any) hookJob {
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return hookJob{Op: op, Payload: payload}
	}
	search, err := p.release(context.Background(), call("fetch", feedCall{"GET", "/api", "t=music&artist=Beethoven"}))
	if err != nil {
		t.Fatal(err)
	}
	feed := string(search.(feedAnswer).Body)
	if strings.Count(feed, "<item>") != 1 || !strings.Contains(feed, `name="files" value="2"`) || !strings.Contains(feed, "/details/concert") {
		t.Fatalf("unexpected search response: %s", feed)
	}
	_, link, _ := strings.Cut(feed, "<link>plugin://archive")
	descriptorPath, _, _ := strings.Cut(link, "</link>")
	descriptor, err := p.release(context.Background(), call("fetch", feedCall{"GET", descriptorPath, ""}))
	if err != nil {
		t.Fatal(err)
	}
	add := call("add", map[string]any{"file": descriptor.(feedAnswer).Body, "category": "music"})
	added, err := p.downloader(context.Background(), add)
	if err != nil {
		t.Fatal(err)
	}
	id := added.(map[string]string)["id"]
	if _, err := p.downloader(context.Background(), add); err != nil {
		t.Fatal(err)
	}
	p.workers.Wait()
	legacy, err := p.downloader(context.Background(), call("add", map[string]any{
		"file": []byte(`{"id":"concert","name":"Music/01 Sonata.flac"}`), "category": "music", "stopped": true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	legacyID := legacy.(map[string]string)["id"]

	restored, err := configured(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.data.Close()
	defer restored.downloads.Close()
	restored.archive = archiveClient{base: testArchiveURL, client: archive}
	oldStatus, err := restored.downloader(context.Background(), call("get", map[string]string{"id": legacyID}))
	if err != nil {
		t.Fatal(err)
	}
	oldJob := oldStatus.(jobStatus)
	if oldJob.State != "paused" || len(oldJob.Files) != 1 || oldJob.Files[0].Name != "01 Sonata.flac" {
		t.Fatalf("unexpected single-track job: %+v", oldJob)
	}
	lookup := call("get", map[string]string{"id": id})
	status, err := restored.downloader(context.Background(), lookup)
	if err != nil {
		t.Fatal(err)
	}
	partial := status.(jobStatus)
	if partial.State != "failed" || partial.Progress != 0.5 {
		t.Fatalf("unexpected partial job: %+v", partial)
	}
	if _, err := restored.downloader(context.Background(), call("resume", map[string]string{"id": id})); err != nil {
		t.Fatal(err)
	}
	restored.workers.Wait()
	status, err = restored.downloader(context.Background(), lookup)
	if err != nil {
		t.Fatal(err)
	}
	completed := status.(jobStatus)
	if completed.State != "finished" || completed.Progress != 1 || len(completed.Files) != 2 || firstTrack.Load() != 1 || secondTrack.Load() != 2 {
		t.Fatalf("unexpected job status: %+v, requests: first=%d second=%d", completed, firstTrack.Load(), secondTrack.Load())
	}
	for name, content := range map[string]string{"01 Sonata.flac": "fLaC", "02 Sonata.flac": "FLAC"} {
		file, err := os.ReadFile(filepath.Join(completed.ContentPath, "Music", name))
		if err != nil || string(file) != content {
			t.Fatalf("unexpected track %s: %q, %v", name, file, err)
		}
	}
}

func TestCompoundSearchWithUnlistedLicenses(t *testing.T) {
	server := &http.Client{Transport: handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/advancedsearch.php":
			query := r.URL.Query().Get("q")
			if query != `mediatype:audio AND (creator:"Hugo Rignold" OR title:"Hugo Rignold") AND title:"Bolero" AND title:"The Sorcerer's Apprentice"` {
				t.Errorf("unexpected Archive query: %q", query)
			}
			fmt.Fprint(w, `{"response":{"numFound":1,"docs":[{"identifier":"orchestra"}]}}`)
		case "/metadata/orchestra":
			fmt.Fprint(w, `{"metadata":{"title":"Bolero The Sorcerer's Apprentice","mediatype":"audio"},"files":[{"name":"Side A Boléro.mp3","source":"original","size":"42"}]}`)
		default:
			t.Errorf("unexpected request %q", r.URL.Path)
			http.NotFound(w, r)
		}
	})}
	client := archiveClient{base: testArchiveURL, client: server, includeUnlisted: true}
	q := url.Values{"artist": {"Hugo Rignold"}, "album": {"Ravel: Bolero / Dukas: The Sorcerer’s Apprentice"}}
	records, err := client.search(context.Background(), q)
	if err != nil || len(records) != 1 || !strings.Contains(records[0].label, "[license unlisted]") {
		t.Fatalf("unexpected results: %+v, %v", records, err)
	}
	client.includeUnlisted = false
	records, err = client.recordings(context.Background(), "orchestra")
	if err != nil || len(records) != 0 {
		t.Fatalf("licensed-only mode returned an unlisted track: %+v, %v", records, err)
	}
}
