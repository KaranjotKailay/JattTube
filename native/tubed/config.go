package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
)

// Config: where things are. The defaults are the head unit's; a JSON file (-c) changes them for tests and a PC.
type Config struct {
	Dir      string `json:"dir"`      // this version's files
	State    string `json:"state"`    // kept between versions, writable for our uid
	Socket   string `json:"socket"`   // the app's
	Group    string `json:"group"`    // who may use the socket: the platform's group of all apps
	UID      int    `json:"uid"`      // the service runs as this after its set-up (component.json "uids")
	Lease    string `json:"lease"`    // mgu-uplink's
	Python   string `json:"python"`   // mgu-python's
	Video    string `json:"video"`    // frame files (kit/renderd/PROTOCOL.md, "Video")
	Sheet    string `json:"sheet"`    // the page of previews
	Lounge   string `json:"lounge"`   // YouTube's TV pairing service
	Name     string `json:"name"`     // what the phone shows
	Resolver string `json:"resolver"` // tests: another worker script
	Thumbs   string `json:"thumbs"`   // tests: another picture host
	OEmbed   string `json:"oembed"`
	Lists    string `json:"lists"`   // tests: another place for searches (innertube.go)
	Node     string `json:"node"`    // the unit's: runs carsound.js
	Media    string `json:"media"`   // sound files the car's player reads: it is another user
	Uplink   string `json:"uplink"`  // mgu-uplink's word on what is connected
	CarWifi  string `json:"carWifi"` // the car's own hotspot
}

func defaults() *Config {
	return &Config{
		Dir: "/var/opt/kk-tubed/current", State: "/var/opt/kk-tubed/state", Socket: "/dev/shm/kk-tubed/tubed.sock",
		Group: "tm_oap_app", UID: 3977, Lease: "/run/mgu-uplink/lease.json", Python: "/var/opt/mgu-python/current/bin/python3",
		Video: "/dev/shm/mgu-video-kktube", Sheet: "/dev/shm/mgu-video-kktube-sheet",
		Lounge: "https://www.youtube.com/api/lounge", Name: "BMW", Thumbs: "https://i.ytimg.com/vi/", OEmbed: "https://www.youtube.com/oembed",
		Lists: "https://www.youtube.com/youtubei/v1/", Node: "/usr/bin/node", Media: "/var/opt/kk-tubed/media", Uplink: "/run/mgu-uplink/status.json", CarWifi: "wlan_bridge",
	}
}

func loadConfig(file string) (*Config, error) {
	c := defaults()
	if file == "" {
		return c, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return c, json.Unmarshal(b, c)
}

func readJSON(file string, v any) bool {
	b, err := os.ReadFile(file)
	return err == nil && json.Unmarshal(b, v) == nil
}

// writeJSON replaces the file in one step, so a power cut leaves the old or the new one.
func writeJSON(file string, v any) {
	b, err := json.Marshal(v)
	if err == nil {
		tmp := file + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, file)
		}
	}
	if err != nil {
		log.Printf("%s: %v", filepath.Base(file), err)
	}
}
