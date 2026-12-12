package main

import (
	"fmt"
	"strings"
)

// texts holds the setup page's words. The page picks Swedish when the
// phone asks for it first, and English otherwise.
type texts struct {
	Lang            string
	Intro           string
	OnCable         string
	CableNoInternet string
	OpenOnHome      string
	OrWifi          string
	NotListed       string
	NoneSeen        string
	OtherName       string
	Password        string
	Join            string
	Help            string
	JoiningTitle    string
	NeedSSID        string
	BadPassword     string
	Busy            string
	BadForm         string

	joining  string
	thenOpen string
	ifFails  string
	failed   map[string]string
}

func (t texts) Joining(ssid string) string  { return fmt.Sprintf(t.joining, ssid) }
func (t texts) ThenOpen(ssid string) string { return fmt.Sprintf(t.thenOpen, ssid) }
func (t texts) IfFails(box string) string   { return fmt.Sprintf(t.ifFails, box) }

func (t texts) joinFailed(ssid, reason string) string {
	msg, ok := t.failed[reason]
	if !ok {
		msg = t.failed[reasonOther]
	}
	return fmt.Sprintf(msg, ssid)
}

var english = texts{
	Lang:            "en",
	Intro:           "Choose your home Wi-Fi. The box joins it and closes this network.",
	OnCable:         "The box is on your home network by cable.",
	CableNoInternet: "The cable is connected, but the box cannot reach the internet through it. Choose your Wi-Fi below instead.",
	OpenOnHome:      "Go back to your usual Wi-Fi and open:",
	OrWifi:          "Or use Wi-Fi instead of the cable",
	NotListed:       "Not in the list? Type its name.",
	NoneSeen:        "The box saw no networks. Type your network's name.",
	OtherName:       "Network name",
	Password:        "Wi-Fi password",
	Join:            "Join",
	Help:            "Help:",
	JoiningTitle:    "Joining your Wi-Fi",
	NeedSSID:        "Choose a network or type its name.",
	BadPassword:     "A Wi-Fi password has 8 to 63 characters.",
	Busy:            "The box is already joining a network. Wait a minute.",
	BadForm:         "Something went wrong. Try again.",
	joining:         "The box is joining %s. Your phone leaves the box's network now.",
	thenOpen:        "Connect your phone to %s again, then open:",
	ifFails:         "If it does not open within two minutes, connect to %s again: the page says what went wrong.",
	failed: map[string]string{
		reasonPassword: "%s did not accept the password. Check it and try again.",
		reasonNotFound: "The box could not find %s. Move it closer to the router, or check the name.",
		reasonAddress:  "The box joined %s but got no address from the router.",
		reasonOther:    "The box could not join %s. Try again.",
	},
}

var swedish = texts{
	Lang:            "sv",
	Intro:           "Välj ditt Wi-Fi hemma. Boxen ansluter och stänger det här nätet.",
	OnCable:         "Boxen är ansluten till ditt hemnät med kabel.",
	CableNoInternet: "Kabeln sitter i, men boxen når inte internet genom den. Välj ditt Wi-Fi nedan i stället.",
	OpenOnHome:      "Gå tillbaka till ditt vanliga Wi-Fi och öppna:",
	OrWifi:          "Eller använd Wi-Fi i stället för kabeln",
	NotListed:       "Saknas nätet? Skriv dess namn.",
	NoneSeen:        "Boxen hittade inga nät. Skriv namnet på ditt nät.",
	OtherName:       "Nätets namn",
	Password:        "Lösenord till Wi-Fi",
	Join:            "Anslut",
	Help:            "Hjälp:",
	JoiningTitle:    "Boxen ansluter",
	NeedSSID:        "Välj ett nät eller skriv dess namn.",
	BadPassword:     "Ett Wi-Fi-lösenord har 8 till 63 tecken.",
	Busy:            "Boxen ansluter redan till ett nät. Vänta en minut.",
	BadForm:         "Något gick fel. Försök igen.",
	joining:         "Boxen ansluter till %s. Telefonen lämnar boxens nät nu.",
	thenOpen:        "Anslut telefonen till %s igen och öppna:",
	ifFails:         "Öppnas inget inom två minuter? Anslut till %s igen, så står det vad som gick fel.",
	failed: map[string]string{
		reasonPassword: "%s godtog inte lösenordet. Kontrollera det och försök igen.",
		reasonNotFound: "Boxen hittade inte %s. Flytta den närmare routern eller kontrollera namnet.",
		reasonAddress:  "Boxen anslöt till %s men fick ingen adress av routern.",
		reasonOther:    "Boxen kunde inte ansluta till %s. Försök igen.",
	},
}

// textsFor picks the first language the browser names that the page has.
func textsFor(acceptLanguage string) texts {
	for _, part := range strings.Split(acceptLanguage, ",") {
		tag := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		switch {
		case tag == "sv" || strings.HasPrefix(tag, "sv-"):
			return swedish
		case tag == "en" || strings.HasPrefix(tag, "en-"):
			return english
		}
	}
	return english
}
