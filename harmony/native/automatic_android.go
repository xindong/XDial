//go:build harmony && arm64

package main

import (
	"encoding/json"
	"errors"

	"github.com/kafeifei/xdial/core/libbox"
)

type scenePlace struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type sceneConditions struct {
	ID        string      `json:"id"`
	SSIDs     string      `json:"ssids"`
	Countries string      `json:"countries"`
	Place     *scenePlace `json:"place,omitempty"`
}

// Local coordinates live inside the encrypted document, alongside their scene.
// Never accept them from a file or include them in the portable projection.
func localConditions(raw, action, input string) (string, error) {
	var cmd sceneConditions
	if action == "set_conditions" {
		if json.Unmarshal([]byte(input), &cmd) != nil {
			return "", errors.New("invalid conditions")
		}
		var err error
		raw, err = libbox.UpdateScenarioConditions(raw, cmd.ID, cmd.SSIDs, cmd.Countries)
		if err != nil {
			return "", err
		}
	}
	var root map[string]json.RawMessage
	var scenes []map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &root) != nil || json.Unmarshal(root["scenarios"], &scenes) != nil {
		return "", errors.New("invalid scenes")
	}
	places := map[string]scenePlace{}
	changed := false
	for _, scene := range scenes {
		var id string
		if json.Unmarshal(scene["id"], &id) != nil {
			return "", errors.New("invalid scenario")
		}
		if action == "set_conditions" && id == cmd.ID {
			if cmd.Place != nil {
				if !cmd.Place.valid() {
					return "", errors.New("invalid place")
				}
				scene["harmony_place"], _ = json.Marshal(cmd.Place)
			} else {
				delete(scene, "harmony_place")
			}
			changed = true
		} else if value, ok := scene["harmony_place"]; ok {
			if action == "import" || action == "runtime_profile" {
				delete(scene, "harmony_place")
				changed = true
				continue
			}
			var place scenePlace
			if json.Unmarshal(value, &place) == nil && place.valid() {
				places[id] = place
			}
		}
	}
	if action == "places" {
		data, err := json.Marshal(places)
		return string(data), err
	}
	if !changed {
		return raw, nil
	}
	root["scenarios"], _ = json.Marshal(scenes)
	data, err := json.Marshal(root)
	return string(data), err
}

func (p scenePlace) valid() bool {
	return p.Latitude >= -90 && p.Latitude <= 90 && p.Longitude >= -180 && p.Longitude <= 180
}

func pickAutomatic(raw, input string) (string, error) {
	var observation struct{ SSID, Country string }
	var doc struct {
		Scenes  json.RawMessage   `json:"scenarios"`
		Regions map[string]string `json:"region_scenarios"`
	}
	if json.Unmarshal([]byte(input), &observation) != nil || json.Unmarshal([]byte(raw), &doc) != nil {
		return "", errors.New("invalid survey")
	}
	regions, _ := json.Marshal(doc.Regions)
	choice, err := libbox.PickScenario(string(doc.Scenes), string(regions), observation.SSID, observation.Country)
	if err != nil {
		return "", err
	}
	if choice == "null" {
		if observation.Country == "" && len(doc.Regions) > 0 {
			return `{"needs_country":true}`, nil
		}
		return "{}", nil
	}
	return choice, nil
}
