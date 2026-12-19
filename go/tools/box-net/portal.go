package main

import (
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// server answers on port 80. On the box's own network it is the setup page,
// and every other host name leads there, which is what makes phones open it
// by themselves. On the home network it sends the browser to Core, so that
// http://ftw.local works without a port.
type server struct {
	ctl      *Controller
	apAddr   netip.Addr
	apNet    netip.Prefix // the box's own network; zero means apAddr/24
	corePort int
	hostname string // the box's .local name, without the suffix
	home     string // the page's own address; default http://<apAddr>/
}

func (s *server) homeURL() string {
	if s.home != "" {
		return s.home
	}
	return "http://" + s.apAddr.String() + "/"
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.onBoxNetwork(r) {
		s.ctl.Seen()
		s.portal(w, r)
		return
	}
	s.toCore(w, r)
}

// onBoxNetwork is true for a request that reached the box's own address
// from a client on the box's own network. The address alone is not enough:
// a computer on the home network can route to 10.42.0.1 through the box's
// cable while that network is up, and must not reach the page without the
// label's password.
func (s *server) onBoxNetwork(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	local, err := netip.ParseAddrPort(addr.String())
	if err != nil || local.Addr().Unmap() != s.apAddr {
		return false
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	network := s.apNet
	if !network.IsValid() {
		network = netip.PrefixFrom(s.apAddr, 24).Masked()
	}
	return network.Contains(remote.Addr().Unmap())
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)

// toCore keeps the name the browser used, so ftw.local stays ftw.local.
func (s *server) toCore(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		host = addr.String()
		if addr.Is6() {
			host = "[" + host + "]"
		}
	} else if !hostPattern.MatchString(host) {
		host = s.localHost(r)
	}
	target := "http://" + host + ":" + strconv.Itoa(s.corePort) + r.URL.RequestURI()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *server) localHost(r *http.Request) string {
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
			a := ap.Addr().Unmap()
			if a.Is6() {
				return "[" + a.String() + "]"
			}
			return a.String()
		}
	}
	return s.hostname + ".local"
}

const maxForm = 4 << 10

func (s *server) portal(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	home := s.homeURL()
	w.Header().Set("Cache-Control", "no-store")
	if host != s.apAddr.String() {
		// A phone's connectivity check lands here: the answer it does not
		// expect tells it to show this page.
		http.Redirect(w, r, home, http.StatusFound)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		s.render(w, r, http.StatusOK, s.ctl.View(), "")
	case r.Method == http.MethodPost && r.URL.Path == "/join":
		s.join(w, r)
	default:
		http.Redirect(w, r, home, http.StatusFound)
	}
}

func (s *server) join(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusBadRequest, s.ctl.View(), "form")
		return
	}
	f := chosen(r.PostForm)
	again := func(status int, problem string) {
		v := s.ctl.View()
		v.LastSSID, v.LastPSK = f.SSID, f.Password
		s.renderForm(w, r, status, v, problem, f)
	}
	switch {
	case f.SSID == "" || len(f.SSID) > 32 || !utf8.ValidString(f.SSID):
		again(http.StatusBadRequest, "ssid")
		return
	case validPSK(f.Password) != nil:
		again(http.StatusBadRequest, "password")
		return
	}
	if !s.ctl.RequestJoin(f.SSID, f.Password, s.ctl.saeOnly(f.SSID)) {
		again(http.StatusConflict, "busy")
		return
	}
	v := s.ctl.View()
	v.LastSSID = f.SSID
	s.renderJoining(w, r, v)
}

// form is what the owner chose on the page. The list and the typed name
// are one choice: a ticked network is the answer, and the typed name
// counts only when "Other network" is ticked (its value is empty) or
// nothing is, so a stray character in a hidden field cannot win.
type form struct {
	SSID     string
	Other    string // the typed name, as typed
	Password string
}

func chosen(v url.Values) form {
	f := form{SSID: v.Get("ssid"), Other: v.Get("other"), Password: v.Get("password")}
	if f.SSID == "" {
		f.SSID = strings.TrimSpace(f.Other)
	}
	return f
}

type page struct {
	T        texts
	Lang     string
	View     PortalView
	Problem  string // a text for what went wrong, if anything
	BoxURL   string
	CableURL string
	// Picked is the listed network to tick; Other the typed name to show
	// with "Other network" ticked, for a name the list does not have.
	Picked string
	Other  string
}

func (s *server) pageFor(r *http.Request, v PortalView, problem string) page {
	t := textsFor(r.Header.Get("Accept-Language"))
	p := page{T: t, Lang: t.Lang, View: v, BoxURL: "http://" + s.hostname + ".local"}
	if v.LastSSID != "" {
		p.Other = v.LastSSID
		for _, n := range v.Networks {
			if n.SSID == v.LastSSID {
				p.Picked, p.Other = v.LastSSID, ""
				break
			}
		}
	}
	if v.Ethernet != nil {
		p.CableURL = "http://" + v.Ethernet.Addr.String()
	}
	switch problem {
	case "":
		if v.LastError != "" && !v.Joining {
			p.Problem = t.joinFailed(v.LastSSID, v.LastError)
		}
	case "ssid":
		p.Problem = t.NeedSSID
	case "password":
		p.Problem = t.BadPassword
	case "busy":
		p.Problem = t.Busy
	default:
		p.Problem = t.BadForm
	}
	return p
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, v PortalView, problem string) {
	s.renderForm(w, r, status, v, problem, form{})
}

// renderForm shows the page again with what the owner sent, so a refusal
// does not empty the form.
func (s *server) renderForm(w http.ResponseWriter, r *http.Request, status int, v PortalView, problem string, f form) {
	p := s.pageFor(r, v, problem)
	if f.Other != "" && p.Picked == "" {
		p.Other = f.Other
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := portalPage.Execute(w, p); err != nil {
		slog.Warn("setup page", "err", err)
	}
}

func (s *server) renderJoining(w http.ResponseWriter, r *http.Request, v PortalView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := joiningPage.Execute(w, s.pageFor(r, v, "")); err != nil {
		slog.Warn("joining page", "err", err)
	}
}

// bars turns a signal strength into a short visual.
func bars(strength uint8) string {
	switch {
	case strength >= 70:
		return "▂▄▆█"
	case strength >= 50:
		return "▂▄▆"
	case strength >= 30:
		return "▂▄"
	default:
		return "▂"
	}
}

const pageStyle = `<style>
:root{--ink:#05080f;--raised:#0b111c;--line:#1b2433;--fg:#eef3ff;--dim:#9aa5b8;--live:#83f52c;--alarm:#ff453a;color-scheme:dark light}
@media (prefers-color-scheme:light){:root{--ink:#f6f7fb;--raised:#fff;--line:#d9dde6;--fg:#0a0f1a;--dim:#545e70;--live:#2f7d00;--alarm:#c5221f}}
*{box-sizing:border-box}
body{margin:0;background:var(--ink);color:var(--fg);font:16px/1.45 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif}
main{max-width:30rem;margin:0 auto;padding:1.25rem 1rem 3rem}
h1{font-size:1.35rem;margin:.25rem 0 1rem}
h2{font-size:1rem;margin:1.5rem 0 .5rem}
p{margin:.5rem 0}
.dim{color:var(--dim)}
.box{background:var(--raised);border:1px solid var(--line);border-radius:12px;padding:.25rem 0;margin:.5rem 0}
label.net{display:flex;align-items:center;gap:.75rem;padding:.7rem 1rem;border-top:1px solid var(--line)}
label.net:first-child{border-top:0}
label.net span.ssid{flex:1;overflow-wrap:anywhere}
label.net span.sig{color:var(--dim);font-size:.8rem;letter-spacing:-1px}
input[type=radio]{width:1.2rem;height:1.2rem;margin:0}
input[type=text],input[type=password]{width:100%;font:inherit;padding:.7rem .8rem;border-radius:10px;border:1px solid var(--line);background:var(--raised);color:var(--fg)}
button{width:100%;font:inherit;font-weight:600;padding:.85rem;border:0;border-radius:12px;background:var(--fg);color:var(--ink);margin-top:1rem}
.problem{border-left:3px solid var(--alarm);padding:.5rem .75rem;background:var(--raised);border-radius:6px}
.ok{border-left:3px solid var(--live);padding:.5rem .75rem;background:var(--raised);border-radius:6px}
.note{border-left:3px solid var(--dim);padding:.5rem .75rem;background:var(--raised);border-radius:6px;margin-top:.75rem}
a{color:inherit}
code{font-size:1rem}
label.show{display:flex;align-items:center;gap:.5rem;margin-top:.6rem;color:var(--dim)}
input[type=checkbox]{width:1.2rem;height:1.2rem;margin:0}
.other{margin-top:.5rem}
@supports selector(:has(a)){form:has(#pick-other:not(:checked)) .other{display:none}}
</style>`

var funcs = template.FuncMap{"bars": bars}

var portalPage = template.Must(template.New("portal").Funcs(funcs).Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.View.Box.SSID}}</title>` + pageStyle + `</head><body><main>
<h1>{{.View.Box.SSID}}</h1>
{{if .Problem}}<p class="problem" role="alert">{{.Problem}}</p>{{end}}
{{if .CableURL}}{{if .View.NoInternet}}<p class="problem">{{.T.CableNoInternet}}</p>{{end}}<div class="ok">
<p><strong>{{.T.OnCable}}</strong></p>
<p>{{.T.OpenOnHome}}</p>
<p><a href="{{.BoxURL}}"><code>{{.BoxURL}}</code></a><br><a href="{{.CableURL}}"><code>{{.CableURL}}</code></a></p>
</div>
<h2>{{.T.OrWifi}}</h2>{{else}}<p>{{.T.Intro}}</p>{{end}}
<form method="post" action="/join">
{{if .View.Networks}}<div class="box">
{{range .View.Networks}}<label class="net"><input type="radio" name="ssid" value="{{.SSID}}"{{if eq .SSID $.Picked}} checked{{end}}><span class="ssid">{{.SSID}}</span><span class="sig">{{if .Secured}}🔒 {{end}}{{bars .Strength}}</span></label>
{{end}}<label class="net"><input type="radio" name="ssid" value="" id="pick-other"{{if .Other}} checked{{end}}><span class="ssid">{{.T.OtherNetwork}}</span></label>
</div>{{else}}<p class="dim">{{.T.NoneSeen}}</p>{{end}}
<div class="other">
<label for="other" class="dim">{{.T.OtherName}}</label>
<input type="text" id="other" name="other" maxlength="32" autocomplete="off" autocapitalize="off" spellcheck="false" value="{{.Other}}">
</div>
<h2><label for="password">{{.T.Password}}</label></h2>
<input type="password" id="password" name="password" maxlength="64" autocomplete="off" autocapitalize="off" spellcheck="false" value="{{.View.LastPSK}}">
<label class="show"><input type="checkbox" id="show-password">{{.T.ShowPassword}}</label>
<button type="submit">{{.T.Join}}</button>
</form>
<script>
var o=document.getElementById("other"),p=document.getElementById("pick-other"),w=document.getElementById("password");
if(o&&p)o.addEventListener("input",function(){p.checked=true});
document.getElementById("show-password").addEventListener("change",function(e){w.type=e.target.checked?"text":"password"});
</script>
<p class="dim">{{.T.Help}} ftw.energy/box</p>
</main></body></html>`))

var joiningPage = template.Must(template.New("joining").Funcs(funcs).Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.View.Box.SSID}}</title>` + pageStyle + `</head><body><main>
<h1>{{.T.JoiningTitle}}</h1>
<p>{{.T.Joining .View.LastSSID}}</p>
<div class="ok"><p><strong>{{.T.IfWorks}}</strong> {{.T.ThenOpen .View.LastSSID}}</p>
<p><a href="{{.BoxURL}}"><code>{{.BoxURL}}</code></a></p></div>
<div class="note"><p><strong>{{.T.IfFailsTitle}}</strong> {{.T.IfFails .View.Box.SSID}}</p></div>
</main></body></html>`))
