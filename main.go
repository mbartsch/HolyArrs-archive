package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const pluginID = "archive"

type plugin struct {
	holy            api
	archive         archiveClient
	data, downloads *os.Root
	ctx             context.Context
	mu              sync.Mutex
	jobs            map[string]job
	active          map[string]bool
	workers         sync.WaitGroup
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Print("INFO Archive plugin starting")
	p, err := configured(ctx)
	if err != nil {
		log.Fatalf("ERROR Archive startup failed: %v", err)
	}
	defer p.data.Close()
	defer p.downloads.Close()
	log.Printf("INFO Archive hooks ready: releases, downloader; restored_jobs=%d", len(p.jobs))
	p.mu.Lock()
	p.schedule()
	p.mu.Unlock()
	var polls sync.WaitGroup
	for _, hook := range []string{"releases", "downloader"} {
		polls.Add(1)
		go func() { defer polls.Done(); p.poll(ctx, hook) }()
	}
	polls.Wait()
	p.workers.Wait()
	log.Print("INFO Archive plugin stopped")
}

func configured(ctx context.Context) (*plugin, error) {
	target, err := url.Parse(os.Getenv("HOLYARRS_PLUGIN_TARGET"))
	token := os.Getenv("HOLYARRS_PLUGIN_TOKEN")
	if err != nil || target.Hostname() == "" || target.User != nil || target.RawQuery != "" ||
		(target.Scheme != "http" && target.Scheme != "https") || token == "" {
		return nil, errors.New("HolyArrs plugin target and token are required")
	}
	dataPath, folder := os.Getenv("HOLYARRS_PLUGIN_DATA"), os.Getenv("HOLYARRS_PLUGIN_FOLDER_DOWNLOADS")
	if !filepath.IsAbs(dataPath) || !filepath.IsAbs(folder) {
		return nil, errors.New("grant the plugin a writable downloads folder")
	}
	data, err := os.OpenRoot(dataPath)
	if err != nil {
		return nil, errors.New("cannot open plugin data folder")
	}
	downloads, err := os.OpenRoot(folder)
	if err != nil {
		data.Close()
		return nil, errors.New("cannot open granted downloads folder")
	}
	p := &plugin{
		holy:    api{strings.TrimRight(target.String(), "/"), token, &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}},
		archive: archiveClient{base: "https://archive.org", client: &http.Client{CheckRedirect: archiveRedirect}, includeUnlisted: os.Getenv("HOLYARRS_PLUGIN_SETTING_INCLUDE_UNLISTED") == "true"},
		data:    data, downloads: downloads, ctx: ctx, jobs: map[string]job{}, active: map[string]bool{},
	}
	if err := p.loadJobs(); err != nil {
		data.Close()
		downloads.Close()
		return nil, err
	}
	return p, nil
}

type hookJob struct {
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Payload json.RawMessage `json:"payload"`
}

func (p *plugin) poll(ctx context.Context, hook string) {
	endpoint := "/api/v1/plugin-hooks/" + hook
	slots := make(chan struct{}, 2)
	var wg sync.WaitGroup
	defer wg.Wait()
	backoff := time.Second
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		var j hookJob
		status, err := p.holy.call(ctx, "GET", endpoint, nil, &j)
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return
			}
			log.Printf("WARN %s poll failed: %v; retry_in=%s", hook, err, backoff)
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		if status == http.StatusNoContent {
			<-slots
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()

			started := time.Now()
			limit := 24 * time.Second
			if hook == "releases" {
				limit = 45 * time.Second
			}
			work, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			var data any
			var err error
			if hook == "releases" {
				data, err = p.release(work, j)
			} else {
				data, err = p.downloader(work, j)
			}
			answer := map[string]any{"job": j.ID, "data": data}
			if err != nil {
				log.Printf("%s job failed: job=%q op=%q elapsed=%s error=%v", hook, j.ID, j.Op, time.Since(started).Round(time.Millisecond), err)
				answer = map[string]any{"job": j.ID, "error": err.Error()}
			}
			reply, done := context.WithTimeout(ctx, 5*time.Second)
			defer done()
			if _, err := p.holy.call(reply, "POST", endpoint, answer, nil); err != nil {
				log.Printf("%s answer failed: job=%q op=%q elapsed=%s work_error=%v reply_error=%v (job may have expired or been cancelled)", hook, j.ID, j.Op, time.Since(started).Round(time.Millisecond), answer["error"], err)
			}
		}()
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
