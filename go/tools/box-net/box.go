package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
)

// Box is what the label on one box says: its name and the password of the
// Wi-Fi network the box opens for setup. The provisioning script writes it
// to the card's boot partition as ftw-box.json when the card is flashed.
type Box struct {
	ID           string `json:"id"`
	WifiPassword string `json:"wifi_password"`
	Country      string `json:"country,omitempty"`
}

var (
	boxIDPattern   = regexp.MustCompile(`^[A-Z0-9]{4,8}$`)
	countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
)

// SSID is the name of the box's own network, as printed on the label.
func (b Box) SSID() string { return "FTW-" + b.ID }

func (b Box) validate() error {
	if !boxIDPattern.MatchString(b.ID) {
		return fmt.Errorf("id %q is not 4 to 8 capital letters or digits", b.ID)
	}
	if err := validPSK(b.WifiPassword); err != nil || b.WifiPassword == "" {
		return errors.New("wifi_password must be 8 to 63 printable ASCII characters")
	}
	if b.Country != "" && !countryPattern.MatchString(b.Country) {
		return fmt.Errorf("country %q is not a two-letter code", b.Country)
	}
	return nil
}

// loadBox reads the label file. A card without one never opens a network:
// a password nobody can read from a label would lock the owner out, and an
// open network would let anyone in range set up the box.
func loadBox(path string) (*Box, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b Box
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := b.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &b, nil
}

// validPSK accepts what WPA2-Personal accepts: no password (an open
// network), 8 to 63 printable ASCII characters, or 64 hex digits.
func validPSK(p string) error {
	if p == "" {
		return nil
	}
	if len(p) == 64 && isHex(p) {
		return nil
	}
	if len(p) < 8 || len(p) > 63 {
		return errPSKLength
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] > 0x7e {
			return errPSKCharacters
		}
	}
	return nil
}

var (
	errPSKLength     = errors.New("password length")
	errPSKCharacters = errors.New("password characters")
)

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
