package main

import (
	"encoding/json"
	"testing"
)

func TestReleaseName(t *testing.T) {
	for _, c := range []struct{ artist, title, date, want string }{
		{"Kevin MacLeod", "Pixelland - Kevin MacLeod", "2015-11-15", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Kevin MacLeod - Pixelland", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{"kevin macleod", "Pixelland", "", "kevin macleod - Pixelland"},
		{"", "Some Album", "2001-01-01", "Some Album (2001)"},
		{"A", "", "2001", ""},
		{"Band", "Live 1999", "1999-05-01", "Band - Live 1999"},
		{"Band", "Album", "19xx", "Band - Album"},
		{"İstanbul", "Şarkı - İSTANBUL", "2020", "İstanbul - Şarkı (2020)"},
		{"Band", "Band", "2020", "Band - Band (2020)"},
		{"Bänd", "Ålbum - Bänd", "2020", "Bänd - Ålbum (2020)"},
		{"Kevin MacLeod", "Kevin MacLeod – Pixelland", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Pixelland — Kevin MacLeod", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Kevin MacLeod: Pixelland", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Pixelland by Kevin MacLeod", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Pixelland By kevin macleod", "2015", "Kevin MacLeod - Pixelland (2015)"},
		{" Kevin  MacLeod\n", "Pixelland\n -  Kevin MacLeod ", " 2015-11-15 ", "Kevin MacLeod - Pixelland (2015)"},
		{"Kevin MacLeod", "Kevin MacLeod: ", "2015", "Kevin MacLeod - Kevin MacLeod: (2015)"},
		{"Band", "Standby Band", "", "Band - Standby Band"},
		{"Band", "Album (2001)", "2001-03", "Band - Album (2001)"},
		{"Band", "Album", "c. 1950", "Band - Album"},
		{"   ", "Album", "2001", "Album (2001)"},
	} {
		if got := releaseName(c.artist, c.title, c.date); got != c.want {
			t.Errorf("releaseName(%q,%q,%q) = %q, want %q", c.artist, c.title, c.date, got, c.want)
		}
	}
}

func TestFirstText(t *testing.T) {
	for raw, want := range map[string]string{`"X"`: "X", `["Y","Z"]`: "Y", `[]`: "", `null`: "", ``: "", `5`: ""} {
		if got := firstText(json.RawMessage(raw)); got != want {
			t.Errorf("firstText(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestReleaseNameCatalogTag(t *testing.T) {
	for _, c := range []struct{ artist, title, date, want string }{
		{"Aydio", "[DWK031] Deltitnu", "2009", "Aydio - Deltitnu (2009)"},
		{"Dumbo Gets Mad", "Dumbo Gets Mad - Eclectic Prawn [BadPanda49]", "", "Dumbo Gets Mad - Eclectic Prawn"},
		{"Various Artists", "[MIXG032] Various Artists - Retrovision", "2013", "Various Artists - Retrovision (2013)"},
		{"Zero Call", "[STQK011] A Struggle Between Right or Wrong", "2012", "Zero Call - A Struggle Between Right or Wrong (2012)"},
		{"Band", "[Live]", "", "Band - [Live]"},
		{"Band", "Album [2CD] [Remaster]", "", "Band - Album [2CD]"},
	} {
		if got := releaseName(c.artist, c.title, c.date); got != c.want {
			t.Errorf("releaseName(%q,%q) = %q, want %q", c.artist, c.title, got, c.want)
		}
	}
}
