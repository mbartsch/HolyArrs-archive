package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

//go:embed holyarrs-plugin.json
var manifest []byte

type job struct {
	Track                             track
	Files                             []downloadFile `json:",omitempty"`
	ID, Name, Category, State, Detail string
	Size, AddedAt                     int64
}

type downloadFile struct {
	Name string
	Size int64
}

func (j job) files() []downloadFile {
	if j.Track.Name != "" {
		return []downloadFile{{Name: j.Track.Name, Size: j.Size}}
	}
	return j.Files
}

func (j job) destination(file downloadFile) string {
	if j.Track.Name != "" {
		return path.Base(file.Name)
	}
	return file.Name
}

func (j job) valid() bool {
	if !itemID.MatchString(j.Track.ID) || j.ID != j.Track.key(j.Category) || j.Size <= 0 ||
		(j.Track.Name != "" && len(j.Files) != 0) {
		return false
	}
	seen := map[string]bool{}
	remaining := j.Size
	for _, file := range j.files() {
		if !validFilename(file.Name) || seen[file.Name] || file.Size <= 0 || file.Size > maxTrackSize || file.Size > remaining {
			return false
		}
		remaining -= file.Size
		seen[file.Name] = true
	}
	return remaining == 0
}

func (p *plugin) loadJobs() error {
	directory, err := p.data.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		body, err := p.data.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		var j job
		if json.Unmarshal(body, &j) != nil || !j.valid() || entry.Name() != j.ID+".json" {
			return errors.New("invalid download journal")
		}
		p.jobs[j.ID] = j
	}
	return nil
}

// save is called with mu held and publishes state only after replacing the journal.
func (p *plugin) save(j job) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	tmp := j.ID + ".tmp"
	if err := p.data.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := p.data.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer p.data.Remove(tmp)
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err := p.data.Rename(tmp, j.ID+".json"); err != nil {
		return err
	}
	p.jobs[j.ID] = j
	return nil
}

func (p *plugin) downloader(ctx context.Context, call hookJob) (any, error) {
	if call.Op == "health" {
		var m struct{ Version string }
		if err := json.Unmarshal(manifest, &m); err != nil || m.Version == "" {
			return nil, errors.New("invalid plugin version")
		}
		return map[string]string{"version": "Internet Archive Music " + m.Version}, nil
	}
	var in struct {
		ID, Name, Category string
		File               []byte
		Stopped            bool
		DeleteFiles        bool `json:"delete_files"`
	}
	if json.Unmarshal(call.Payload, &in) != nil {
		return nil, errors.New("invalid downloader request")
	}
	if call.Op == "add" {
		t, err := parseTrack(in.File)
		if err != nil {
			return nil, err
		}
		id := t.key(in.Category)
		p.mu.Lock()
		_, exists := p.jobs[id]
		p.mu.Unlock()
		if exists {
			log.Printf("INFO Archive download already registered: job=%s item=%q", id[:12], t.ID)
			return map[string]string{"id": id}, nil
		}
		records, err := p.archive.recordings(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		j := job{Track: t, ID: id, Category: in.Category, AddedAt: time.Now().Unix(), State: "queued"}
		if in.Stopped {
			j.State = "paused"
		}
		for _, record := range records {
			if t.Name != "" && record.track != t {
				continue
			}
			j.Size += record.size
			if t.Name == "" {
				j.Name = record.album
				j.Files = append(j.Files, downloadFile{record.Name, record.size})
			} else {
				j.Name = record.label
			}
		}
		if !j.valid() {
			return nil, errors.New("Archive.org release has no valid set of downloadable files")
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, exists := p.jobs[id]; !exists {
			if err := p.save(j); err != nil {
				return nil, errors.New("could not save download job")
			}
			log.Printf("INFO Archive download registered: job=%s item=%q state=%s files=%d bytes=%d", id[:12], t.ID, j.State, len(j.files()), j.Size)
			p.schedule()
		}
		return map[string]string{"id": id}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if call.Op == "list" {
		out := []jobStatus{}
		for _, j := range p.jobs {
			if j.Category == in.Category {
				out = append(out, p.status(j))
			}
		}
		return out, nil
	}
	j, ok := p.jobs[in.ID]
	if !ok {
		return nil, errors.New("download not found")
	}
	switch call.Op {
	case "get":
		return p.status(j), nil
	case "remove":
		if in.DeleteFiles {
			return nil, errors.New("use Keep files to remove this job")
		}
		if p.active[j.ID] {
			return nil, errors.New("download is active; retry removal after it finishes")
		}
		if err := p.data.Remove(j.ID + ".json"); err != nil {
			return nil, errors.New("could not remove download job")
		}
		delete(p.jobs, j.ID)
		log.Printf("INFO Archive job removed: job=%s", j.ID[:12])
		return nil, nil
	case "pause", "resume":
		if p.active[j.ID] {
			return nil, errors.New("download is already active")
		}
		if j.State == "finished" {
			return nil, nil
		}
		j.State, j.Detail = "queued", ""
		if call.Op == "pause" {
			j.State = "paused"
		}
		if err := p.save(j); err != nil {
			return nil, errors.New("could not save download job")
		}
		log.Printf("INFO Archive job changed: job=%s state=%s", j.ID[:12], j.State)
		p.schedule()
		return nil, nil
	default:
		return nil, errors.New("unsupported downloader operation")
	}
}

type jobStatus struct {
	ID, Name, Category, SavePath, ContentPath, State, Detail string
	Size, AddedAt                                            int64
	Progress                                                 float64
	Files                                                    []trackStatus
}

type trackStatus struct {
	Name     string
	Size     int64
	Progress float64
}

func (p *plugin) status(j job) jobStatus {
	folder := filepath.Join(p.downloads.Name(), j.ID)
	state := j.State
	if p.active[j.ID] {
		state = "downloading"
	}
	files := make([]trackStatus, 0, len(j.files()))
	var completed int64
	for _, file := range j.files() {
		name := j.destination(file)
		var progress float64
		done := state == "finished"
		if !done {
			stat, err := p.downloads.Lstat(filepath.Join(j.ID, name))
			done = err == nil && stat.Mode().IsRegular() && stat.Size() == file.Size
		}
		if done {
			progress = 1
			completed += file.Size
		}
		files = append(files, trackStatus{Name: name, Size: file.Size, Progress: progress})
	}
	return jobStatus{
		ID: j.ID, Name: j.Name, Category: j.Category, SavePath: folder, ContentPath: folder, State: state, Detail: j.Detail,
		Size: j.Size, AddedAt: j.AddedAt, Progress: float64(completed) / float64(j.Size), Files: files,
	}
}

// schedule starts at most two transfers and is called with mu held.
func (p *plugin) schedule() {
	if p.ctx.Err() != nil {
		return
	}
	for id, j := range p.jobs {
		if len(p.active) >= 2 {
			return
		}
		if j.State != "queued" || p.active[id] {
			continue
		}
		p.active[id] = true
		p.workers.Go(func() {
			started := time.Now()
			log.Printf("INFO Archive download started: job=%s item=%q files=%d bytes=%d", id[:12], j.Track.ID, len(j.files()), j.Size)
			ctx, cancel := context.WithTimeout(p.ctx, 30*time.Minute)
			err := p.transfer(ctx, j)
			cancel()
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.active, id)
			elapsed := time.Since(started).Round(time.Millisecond)
			switch {
			case err == nil:
				log.Printf("INFO Archive download finished: job=%s bytes=%d elapsed=%s", id[:12], j.Size, elapsed)
			case p.ctx.Err() != nil:
				log.Printf("INFO Archive download interrupted by shutdown: job=%s elapsed=%s", id[:12], elapsed)
			default:
				log.Printf("WARN Archive download failed: job=%s elapsed=%s error=%v", id[:12], elapsed, err)
			}
			if p.ctx.Err() == nil || err == nil {
				j.State = "finished"
				if err != nil {
					j.State, j.Detail = "failed", err.Error()
				}
				if err := p.save(j); err != nil {
					log.Printf("ERROR Archive could not save transfer status: job=%s", id[:12])
					j.State, j.Detail = "failed", "could not save transfer status"
					p.jobs[id] = j
				}
			}
			p.schedule()
		})
	}
}

func (p *plugin) transfer(ctx context.Context, j job) error {
	if err := p.downloads.Mkdir(j.ID, 0750); err != nil && !errors.Is(err, fs.ErrExist) {
		return errors.New("could not create download directory")
	}
	folder, err := p.downloads.OpenRoot(j.ID)
	if err != nil {
		return errors.New("could not open download directory")
	}
	defer folder.Close()
	for i, file := range j.files() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("INFO Archive track started: job=%s file=%d/%d format=%s bytes=%d", j.ID[:12], i+1, len(j.files()), strings.ToLower(path.Ext(file.Name)), file.Size)
		if err := p.transferFile(ctx, folder, j, file); err != nil {
			return fmt.Errorf("track %d of %d: %w", i+1, len(j.files()), err)
		}
		log.Printf("INFO Archive track ready: job=%s file=%d/%d", j.ID[:12], i+1, len(j.files()))
	}
	return nil
}

func (p *plugin) transferFile(ctx context.Context, folder *os.Root, j job, trackFile downloadFile) error {
	name := j.destination(trackFile)
	if err := folder.MkdirAll(path.Dir(name), 0750); err != nil {
		return errors.New("could not create track directory")
	}
	if stat, err := folder.Lstat(name); err == nil {
		if stat.Mode().IsRegular() && stat.Size() == trackFile.Size {
			log.Printf("INFO Archive found completed track on disk: job=%s", j.ID[:12])
			return nil
		}
		return errors.New("destination file already exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return errors.New("could not inspect download destination")
	}

	segments := strings.Split(trackFile.Name, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	response, err := p.archive.get(ctx, "/download/"+url.PathEscape(j.Track.ID)+"/"+strings.Join(segments, "/"))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.ContentLength >= 0 && response.ContentLength != trackFile.Size {
		return errors.New("Archive.org track size changed")
	}
	temp := name + ".part"
	if err := folder.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("could not clear partial track")
	}
	file, err := folder.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return errors.New("could not open partial track")
	}
	defer folder.Remove(temp)
	progress := &transferProgress{file: file, id: j.ID[:12], total: trackFile.Size, last: time.Now()}
	n, copyErr := io.Copy(progress, io.LimitReader(response.Body, trackFile.Size+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return errors.New("track transfer interrupted")
	}
	if n != trackFile.Size {
		return fmt.Errorf("track size mismatch: received %d of %d bytes", n, trackFile.Size)
	}
	if err := folder.Link(temp, name); err != nil {
		return errors.New("could not finalize track")
	}
	return nil
}

// transferProgress logs at most one update every ten seconds per transfer.
type transferProgress struct {
	file           io.Writer
	id             string
	total, written int64
	last           time.Time
}

func (p *transferProgress) Write(data []byte) (int, error) {
	n, err := p.file.Write(data)
	p.written += int64(n)
	if time.Since(p.last) >= 10*time.Second {
		log.Printf("INFO Archive download progress: job=%s bytes=%d total=%d", p.id, p.written, p.total)
		p.last = time.Now()
	}
	return n, err
}
