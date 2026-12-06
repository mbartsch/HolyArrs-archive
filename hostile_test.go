package main

import (
	"net/http"
	"net/url"
	"testing"
)

func TestHostileNames(t *testing.T) {
	for _, n := range []string{"../x.mp3", "a/../../x.flac", "/abs.mp3", "a\b.mp3", "x.exe", "x.mp3\n", "a//b.mp3", "./x.mp3", "", "x.MP3.sh"} {
		if validFilename(n) {
			t.Errorf("validFilename(%q) accepted", n)
		}
	}
	for _, n := range []string{"Disc 1/01 Song.flac", "x.MP3", "Ålbum/ß.ogg"} {
		if !validFilename(n) {
			t.Errorf("validFilename(%q) refused", n)
		}
	}
	for _, b := range []string{`{"id":"../etc"}`, `{"id":"a b"}`, `{"id":"x","name":"../y.mp3"}`, `{"id":""}`, `[]`, `{"id":"` + string(make([]byte, 1100)) + `"}`} {
		if _, err := parseTrack([]byte(b)); err == nil {
			t.Errorf("parseTrack(%.40q) accepted", b)
		}
	}
}

func TestHostileRedirects(t *testing.T) {
	for _, u := range []string{"http://ia800.us.archive.org/x", "https://archive.org.evil.com/x", "https://evilarchive.org/x", "https://user@archive.org/x", "https://archive.org:8443/x", "https://127.0.0.1/x", "file:///etc/passwd"} {
		p, _ := url.Parse(u)
		if archiveRedirect(&http.Request{URL: p}, nil) == nil {
			t.Errorf("redirect to %s allowed", u)
		}
	}
	p, _ := url.Parse("https://ia800.us.archive.org/1/items/x/y.mp3")
	if archiveRedirect(&http.Request{URL: p}, nil) != nil {
		t.Error("real download host refused")
	}
	if archiveRedirect(&http.Request{URL: p}, make([]*http.Request, 5)) == nil {
		t.Error("6th hop allowed")
	}
}
