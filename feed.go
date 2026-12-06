package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"net/url"
	"path"
	"strings"
)

type feedCall struct{ Method, Path, Query string }
type feedAnswer struct {
	Status int    `json:"status"`
	Type   string `json:"type"`
	Body   []byte `json:"body"`
}

func (p *plugin) release(ctx context.Context, j hookJob) (any, error) {
	var request feedCall
	if j.Op != "fetch" || json.Unmarshal(j.Payload, &request) != nil {
		return nil, errors.New("invalid source request")
	}
	if request.Method != "GET" {
		return feedAnswer{Status: 405}, nil
	}
	if key, ok := strings.CutPrefix(request.Path, "/get/"); ok {
		if len(key) > 2048 {
			return feedAnswer{Status: 404}, nil
		}
		body, err := base64.RawURLEncoding.DecodeString(key)
		if err != nil {
			return feedAnswer{Status: 404}, nil
		}
		selected, err := parseTrack(body)
		if err != nil {
			return feedAnswer{Status: 404}, nil
		}
		log.Printf("DEBUG Archive release descriptor requested: item=%q release=%s single_track=%t", selected.ID, selected.key("")[:12], selected.Name != "")
		return feedAnswer{200, "application/json", body}, nil
	}
	if request.Path != "/api" {
		return feedAnswer{Status: 404}, nil
	}
	q, err := url.ParseQuery(request.Query)
	if err != nil {
		return nil, errors.New("invalid source query")
	}
	switch q.Get("t") {
	case "caps":
		log.Print("DEBUG Archive source capabilities requested")
		return feedAnswer{200, "application/xml", []byte(`<?xml version="1.0"?><caps><server title="Internet Archive Music"/><limits max="200" default="100"/><searching><search available="yes" supportedParams="q"/><music-search available="yes" supportedParams="q,artist,album,year"/></searching><categories><category id="3000" name="Audio"/></categories></caps>`)}, nil
	case "search", "music":
	default:
		return nil, errors.New("only music searches are supported")
	}
	records, err := p.archive.search(ctx, q)
	if err != nil {
		return nil, err
	}
	type release struct {
		id, title, license, format string
		size                       int64
		files                      int
	}
	releases := []release{}
	byID := map[string]int{}
	for _, record := range records {
		index, exists := byID[record.ID]
		if !exists {
			index = len(releases)
			byID[record.ID] = index
			releases = append(releases, release{id: record.ID, title: record.album, license: record.license})
		}
		releases[index].size += record.size
		releases[index].files++
		// The name carries the lowest format in the item, so quality rules never overrate it.
		if ext := strings.ToLower(path.Ext(record.Name)); releases[index].format == "" || formatRank[ext] < formatRank[releases[index].format] {
			releases[index].format = ext
		}
	}
	items := make([]rssItem, 0, len(releases))
	for _, record := range releases {
		if record.format != "" {
			record.title += " [" + strings.ToUpper(strings.TrimPrefix(record.format, ".")) + "]"
		}
		descriptor := track{ID: record.id}
		body, _ := json.Marshal(descriptor)
		link := "plugin://" + pluginID + "/get/" + base64.RawURLEncoding.EncodeToString(body)
		items = append(items, rssItem{
			Title: record.title, GUID: descriptor.key(""), Link: link, Comments: "https://archive.org/details/" + record.id,
			Description: record.license, Category: "3000", Size: record.size,
			Enclosure: enclosure{link, record.size, "application/json"},
			Attrs:     []attribute{{"category", "3000"}, {"files", fmt.Sprint(record.files)}},
		})
	}
	return rss(items, q), nil
}

type attribute struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}
type enclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}
type rssItem struct {
	Title       string      `xml:"title"`
	GUID        string      `xml:"guid"`
	Link        string      `xml:"link"`
	Comments    string      `xml:"comments"`
	Description string      `xml:"description"`
	Size        int64       `xml:"size"`
	Category    string      `xml:"category"`
	Enclosure   enclosure   `xml:"enclosure"`
	Attrs       []attribute `xml:"torznab:attr"`
}

func rss(items []rssItem, q url.Values) feedAnswer {
	offset, limit := 0, 100
	fmt.Sscan(q.Get("offset"), &offset)
	fmt.Sscan(q.Get("limit"), &limit)
	offset = min(max(offset, 0), len(items))
	limit = min(max(limit, 1), 200)
	v := struct {
		XMLName   xml.Name  `xml:"rss"`
		Version   string    `xml:"version,attr"`
		Namespace string    `xml:"xmlns:torznab,attr"`
		Title     string    `xml:"channel>title"`
		Items     []rssItem `xml:"channel>item"`
	}{Version: "2.0", Namespace: "http://torznab.com/schemas/2015/feed", Title: "Internet Archive Music", Items: items[offset:min(offset+limit, len(items))]}
	log.Printf("DEBUG Archive feed response: offset=%d limit=%d returned=%d", offset, limit, len(v.Items))
	b, err := xml.Marshal(v)
	if err != nil {
		return feedAnswer{Status: 500}
	}
	return feedAnswer{200, "application/xml", append([]byte(xml.Header), b...)}
}
