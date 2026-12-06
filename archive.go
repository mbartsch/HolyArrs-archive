package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxTrackSize = 512 << 20

var itemID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
var yearPattern = regexp.MustCompile(`^[0-9]{4}$`)
var licensePattern = regexp.MustCompile(`^/(?:publicdomain/(?:zero|mark)/1\.0|licenses/(?:by|by-sa|by-nd|by-nc|by-nc-sa|by-nc-nd)/(?:1\.0|2\.0|2\.5|3\.0|4\.0))/?$`)
var catalogTag = regexp.MustCompile(`^\[[^\]]*\]\s*|\s*\[[^\]]*\]$`)
var formatRank = map[string]int{".flac": 5, ".wav": 4, ".m4a": 3, ".mp3": 2, ".ogg": 1}

type track struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type recording struct {
	track
	label, album, license string
	size                  int64
}

func (t track) key(category string) string {
	data, _ := json.Marshal([3]string{t.ID, t.Name, category})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func parseTrack(b []byte) (track, error) {
	var t track
	if len(b) > 1024 || json.Unmarshal(b, &t) != nil || !itemID.MatchString(t.ID) || (t.Name != "" && !validFilename(t.Name)) {
		return track{}, errors.New("invalid Archive.org release descriptor")
	}
	return t, nil
}

func validFilename(name string) bool {
	if len(name) == 0 || len(name) > 512 || strings.ContainsAny(name, "\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 240 {
			return false
		}
	}
	return formatRank[strings.ToLower(path.Ext(name))] > 0
}

type metadata struct {
	Metadata struct {
		Title            string
		Creator          json.RawMessage `json:"creator"`
		Date             string          `json:"date"`
		MediaType        string          `json:"mediatype"`
		License          string          `json:"licenseurl"`
		Rights           string          `json:"rights"`
		AccessRestricted json.RawMessage `json:"access-restricted-item"`
		NoDownload       json.RawMessage `json:"nodownload"`
	}
	Files []struct {
		Name, Title, Original, Source string
		Size                          json.RawMessage
		Private                       json.RawMessage
	}
}

func flagged(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "false", `"false"`, `"0"`, "0", `""`:
		return false
	default:
		return true
	}
}

func (m metadata) tracks(id string, includeUnlisted bool) []recording {
	switch {
	case m.Metadata.MediaType != "audio":
		log.Printf("DEBUG Archive item skipped: item=%q reason=not_audio", id)
		return nil
	case flagged(m.Metadata.AccessRestricted) || flagged(m.Metadata.NoDownload):
		log.Printf("DEBUG Archive item skipped: item=%q reason=download_restricted", id)
		return nil
	}
	const unlistedLicense = "License unlisted on Archive.org"
	licenseURL := unlistedLicense
	licenseValue := strings.TrimSpace(m.Metadata.License)
	unlisted := licenseValue == "" && strings.TrimSpace(m.Metadata.Rights) == ""
	if !unlisted || !includeUnlisted {
		license, err := url.Parse(licenseValue)
		if err != nil || (license.Scheme != "https" && license.Scheme != "http") ||
			(license.Host != "creativecommons.org" && license.Host != "www.creativecommons.org") || license.User != nil ||
			!licensePattern.MatchString(license.Path) {
			log.Printf("DEBUG Archive item skipped: item=%q reason=no_supported_license license_present=%t", id, licenseValue != "")
			return nil
		}
		licenseURL = "https://creativecommons.org" + license.Path
	}
	albumTitle := releaseName(firstText(m.Metadata.Creator), strings.TrimSpace(m.Metadata.Title), m.Metadata.Date)
	if albumTitle == "" {
		albumTitle = id
	}
	if unlisted {
		albumTitle += " [license unlisted]"
	}
	var result []recording
	groups := map[string]int{}
	var unsupported, private, badSize, orphan, duplicates int
	for _, f := range m.Files {
		if flagged(f.Private) {
			private++
			continue
		}
		if !validFilename(f.Name) {
			unsupported++
			continue
		}
		size, err := strconv.ParseInt(strings.Trim(string(f.Size), `"`), 10, 64)
		if err != nil || size <= 0 || size > maxTrackSize {
			badSize++
			continue
		}
		stem := f.Name
		if f.Source != "original" {
			if f.Original == "" {
				orphan++
				continue
			}
			stem = f.Original
		}
		label := strings.TrimSpace(f.Title)
		if label == "" {
			label = strings.TrimSuffix(path.Base(f.Name), path.Ext(f.Name))
		}
		if m.Metadata.Title != "" && !strings.EqualFold(label, m.Metadata.Title) {
			label = m.Metadata.Title + " - " + label
		}
		label += " [" + strings.ToUpper(strings.TrimPrefix(path.Ext(f.Name), ".")) + "]"
		if unlisted {
			label += " [license unlisted]"
		}
		record := recording{track: track{id, f.Name}, label: label, album: albumTitle, license: licenseURL, size: size}
		if n, ok := groups[stem]; ok {
			duplicates++
			if formatRank[strings.ToLower(path.Ext(f.Name))] > formatRank[strings.ToLower(path.Ext(result[n].Name))] {
				result[n] = record
			}
			continue
		}
		groups[stem] = len(result)
		result = append(result, record)
	}
	formats := map[string]int{}
	for _, recording := range result {
		formats[strings.ToLower(path.Ext(recording.Name))]++
	}
	log.Printf("DEBUG Archive track selection: item=%q license=%q selected=%d formats=%v unsupported_or_unsafe=%d private=%d invalid_size=%d missing_original=%d duplicate_formats=%d",
		id, licenseURL, len(result), formats, unsupported, private, badSize, orphan, duplicates)
	return result
}

type archiveClient struct {
	base            string
	client          *http.Client
	includeUnlisted bool
}

func archiveRedirect(req *http.Request, via []*http.Request) error {
	host := strings.ToLower(req.URL.Hostname())
	if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil || (req.URL.Port() != "" && req.URL.Port() != "443") ||
		(host != "archive.org" && !strings.HasSuffix(host, ".archive.org")) {
		log.Printf("WARN Archive redirect refused: hop=%d", len(via))
		return errors.New("unexpected Archive.org redirect")
	}
	log.Printf("DEBUG Archive redirect accepted: host=%q hop=%d", host, len(via))
	return nil
}

func (a archiveClient) get(ctx context.Context, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+endpoint, nil)
	if err != nil {
		return nil, errors.New("could not create Archive.org request")
	}
	started := time.Now()
	route, _, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	log.Printf("DEBUG Archive HTTP request: route=%s", route)
	req.Header.Set("User-Agent", "HolyArrs-archive/0.1 (https://github.com/mbartsch/HolyArrs-archive)")
	response, err := a.client.Do(req)
	if err != nil {
		reason := "transport"
		var netErr net.Error
		var dnsErr *net.DNSError
		switch {
		case errors.Is(err, context.Canceled):
			reason = "canceled"
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
			reason = "timeout"
		case errors.As(err, &dnsErr):
			reason = "dns"
		}
		log.Printf("WARN Archive HTTP failed: route=%s reason=%s elapsed=%s", route, reason, time.Since(started).Round(time.Millisecond))
		return nil, errors.New("Archive.org request failed")
	}
	log.Printf("DEBUG Archive HTTP response: route=%s status=%d content_length=%d elapsed=%s", route, response.StatusCode, response.ContentLength, time.Since(started).Round(time.Millisecond))
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("Archive.org returned HTTP %d", response.StatusCode)
	}
	return response, nil
}

func (a archiveClient) read(ctx context.Context, endpoint string, out any) error {
	response, err := a.get(ctx, endpoint)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return readJSON(response.Body, out)
}

func (a archiveClient) recordings(ctx context.Context, id string) ([]recording, error) {
	started := time.Now()
	var m metadata
	if err := a.read(ctx, "/metadata/"+url.PathEscape(id), &m); err != nil {
		return nil, err
	}
	records := m.tracks(id, a.includeUnlisted)
	log.Printf("INFO Archive metadata: item=%q files=%d eligible_tracks=%d elapsed=%s", id, len(m.Files), len(records), time.Since(started).Round(time.Millisecond))
	return records, nil
}

// compoundWorks recognizes album titles that name multiple composers and works.
func compoundWorks(text string) []string {
	parts := strings.Split(text, "/")
	if len(parts) < 2 {
		return nil
	}
	var works []string
	for _, part := range parts {
		composer, work, found := strings.Cut(part, ":")
		work = strings.TrimSpace(work)
		if !found || strings.TrimSpace(composer) == "" || work == "" {
			return nil
		}
		works = append(works, work)
	}
	return works
}

func (a archiveClient) search(ctx context.Context, q url.Values) ([]recording, error) {
	started := time.Now()
	normalize := strings.NewReplacer("’", "'", "‘", "'")
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	phrase := func(text string) string { return `"` + quote.Replace(normalize.Replace(text)) + `"` }
	terms := []string{"mediatype:audio"}
	if !a.includeUnlisted {
		terms = append(terms, "licenseurl:*")
	}
	filterCount := len(terms)
	for _, key := range []string{"artist", "album", "q"} {
		text := strings.TrimSpace(q.Get(key))
		if len(text) > 250 || strings.ContainsFunc(text, unicode.IsControl) {
			return nil, errors.New("invalid search text")
		}
	}
	if artist := strings.TrimSpace(q.Get("artist")); artist != "" {
		name := phrase(artist)
		terms = append(terms, "(creator:"+name+" OR title:"+name+")")
	}
	works := compoundWorks(q.Get("album"))
	if len(works) == 0 && strings.TrimSpace(q.Get("album")) == "" {
		works = compoundWorks(q.Get("q"))
	}
	if len(works) > 0 {
		// Search each work title independently of its composer credit.
		for _, work := range works {
			terms = append(terms, "title:"+phrase(work))
		}
	} else {
		for _, field := range []struct{ key, fields string }{{"album", "title,subject"}, {"q", "title,creator,subject"}} {
			if text := strings.TrimSpace(q.Get(field.key)); text != "" {
				var alternatives []string
				for name := range strings.SplitSeq(field.fields, ",") {
					alternatives = append(alternatives, name+":"+phrase(text))
				}
				terms = append(terms, "("+strings.Join(alternatives, " OR ")+")")
			}
		}
	}
	if len(terms) == filterCount {
		log.Print("INFO Archive search skipped: no search terms")
		return nil, nil
	}
	if year := q.Get("year"); yearPattern.MatchString(year) {
		terms = append(terms, "year:"+year)
	}
	params := url.Values{"q": {strings.Join(terms, " AND ")}, "fl[]": {"identifier"}, "rows": {"8"}, "output": {"json"}}
	endpoint := "/advancedsearch.php?" + params.Encode()
	log.Printf("INFO Archive search parameters: type=%q artist=%q album=%q q=%q year=%q", q.Get("t"), q.Get("artist"), q.Get("album"), q.Get("q"), q.Get("year"))
	log.Printf("DEBUG Archive search query: q=%q", params.Get("q"))
	log.Printf("DEBUG Archive search URL: %s", a.base+endpoint)
	var result struct {
		Error    string
		Response struct {
			NumFound int
			Docs     []struct{ Identifier string }
		}
	}
	if err := a.read(ctx, endpoint, &result); err != nil {
		return nil, err
	}
	if result.Error != "" {
		return nil, errors.New("Archive.org rejected the search")
	}
	docs := result.Response.Docs[:min(len(result.Response.Docs), 8)]
	log.Printf("DEBUG Archive search candidates: total_matches=%d inspecting=%d", result.Response.NumFound, len(docs))
	tracks := make([][]recording, len(docs))
	failures := make([]error, len(docs))
	var workers sync.WaitGroup
	for i, doc := range docs {
		if !itemID.MatchString(doc.Identifier) {
			continue
		}
		workers.Go(func() {
			tracks[i], failures[i] = a.recordings(ctx, doc.Identifier)
			if failures[i] != nil {
				log.Printf("WARN Archive metadata failed: item=%q error=%v", doc.Identifier, failures[i])
			}
		})
	}
	workers.Wait()
	var all []recording
	for _, list := range tracks {
		all = append(all, list...)
	}
	log.Printf("INFO Archive search finished: items=%d eligible_tracks=%d elapsed=%s", len(docs), len(all), time.Since(started).Round(time.Millisecond))
	if len(all) == 0 {
		for _, err := range failures {
			if err != nil {
				return nil, err
			}
		}
	}
	return all, nil
}

// firstText reads a metadata field that Archive.org sends as a string or a list.
func firstText(raw json.RawMessage) string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return strings.TrimSpace(one)
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 {
		return strings.TrimSpace(many[0])
	}
	return ""
}

// releaseName names a release "Artist - Album (Year)", the order music
// Sources use, whatever order the uploader wrote the item title in.
func releaseName(artist, title, date string) string {
	artist, title, date = strings.Join(strings.Fields(artist), " "), strings.Join(strings.Fields(title), " "), strings.TrimSpace(date)
	// Netlabels wrap their catalogue number in brackets ("[DWK031] Album", "Album [BadPanda49]").
	// Left in, it becomes part of the album and the album never matches.
	if t := strings.TrimSpace(catalogTag.ReplaceAllString(title, "")); t != "" {
		title = t
	}
	if artist != "" && title != "" {
		// Uploaders separate the credit with hyphens, dashes, colons or "by".
		for _, sep := range []string{" - ", " – ", " — ", ": "} {
			if n := len(artist) + len(sep); len(title) > n && strings.EqualFold(title[:n], artist+sep) {
				title = strings.TrimSpace(title[n:])
				break
			}
		}
		for _, sep := range []string{" - ", " – ", " — ", " by "} {
			if n := len(artist) + len(sep); len(title) > n && strings.EqualFold(title[len(title)-n:], sep+artist) {
				title = strings.TrimSpace(title[:len(title)-n])
				break
			}
		}
		title = artist + " - " + title
	}
	if title != "" && len(date) >= 4 && yearPattern.MatchString(date[:4]) && !strings.Contains(title, date[:4]) {
		title += " (" + date[:4] + ")"
	}
	return title
}
