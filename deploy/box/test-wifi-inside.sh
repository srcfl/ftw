#!/usr/bin/env bash
# Runs as root inside the Debian VM that deploy/box/test-wifi.sh starts; that
# script copies this file, ftw-box-net and rootfs/ to /root/box. Three
# simulated radios: wlan0 is the box (NetworkManager and ftw-box-net), wlan1
# a phone in netns "phone", wlan2 the home router in netns "home" (hostapd
# and dnsmasq, network Hemma, password hemligt123).
set -euo pipefail
B=/root/box
log() { echo "== $*"; }
fails=0
check() { if "${@:2}"; then echo "ok    $1"; else echo "FAIL  $1"; fails=$((fails+1)); fi; }

log "clean up an earlier run"
systemctl stop ftw-box-net.service 2>/dev/null || true
for ns in home phone; do ip netns pids $ns 2>/dev/null | xargs -r kill 2>/dev/null || true; ip netns del $ns 2>/dev/null || true; done
pkill hostapd 2>/dev/null || true
[ -f /run/phone-wpa.pid ] && kill "$(cat /run/phone-wpa.pid)" 2>/dev/null || true
pkill -f "dnsmasq --interface=wlan2" 2>/dev/null || true
for c in $(nmcli -t -f UUID,NAME con show 2>/dev/null | awk -F: '$2 ~ /^(ftw-wifi|ftw-setup)/ {print $1}'); do nmcli con delete "$c" >/dev/null || true; done
rmmod mac80211_hwsim 2>/dev/null || true
sleep 1

log "packages"
DEBIAN_FRONTEND=noninteractive apt-get -qq update
DEBIAN_FRONTEND=noninteractive apt-get -y -qq install network-manager dnsmasq-base hostapd wpasupplicant iw nftables polkitd curl udhcpc dnsmasq-base >/dev/null

log "radios"
modprobe mac80211_hwsim radios=3
sleep 2
iw dev | grep Interface

log "home network in netns home (wlan2): Hemma / hemligt123"
ip netns add home; ip netns add phone
iw phy "$(cat /sys/class/net/wlan2/phy80211/name)" set netns name home
iw phy "$(cat /sys/class/net/wlan1/phy80211/name)" set netns name phone
cat > /root/home-hostapd.conf <<EOF
interface=wlan2
ssid=Hemma
hw_mode=g
channel=1
wpa=2
wpa_passphrase=hemligt123
wpa_key_mgmt=WPA-PSK
rsn_pairwise=CCMP
EOF
ip netns exec home ip link set lo up
ip netns exec home ip addr add 192.168.50.1/24 dev wlan2
ip netns exec home hostapd -B /root/home-hostapd.conf >/dev/null
ip netns exec home dnsmasq --interface=wlan2 --bind-interfaces --port=0 \
  --dhcp-range=192.168.50.10,192.168.50.50,1h --pid-file=/run/home-dnsmasq.pid --dhcp-leasefile=/run/home.leases

log "box: NetworkManager owns wlan0 only"
cat > /etc/NetworkManager/conf.d/99-hwsim-test.conf <<'EOF'
[keyfile]
unmanaged-devices=except:interface-name:wlan0
EOF
systemctl restart NetworkManager
sleep 3
nmcli -t -f DEVICE,TYPE,STATE dev

log "box: install ftw-box-net as on the image"
hostnamectl set-hostname ftw
mkdir -p /boot/firmware
printf '{"id":"TEST","wifi_password":"test-pass-1234","country":"SE"}\n' > /boot/firmware/ftw-box.json
(cd $B/rootfs && find . -type f) | while read -r f; do install -D -m 0644 "$B/rootfs/$f" "/${f#./}"; done
install -D -m 0755 $B/ftw-box-net /usr/local/libexec/ftw-box-net
id ftw-net >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin ftw-net
systemctl daemon-reload
systemctl reload NetworkManager   # the image's internet check
systemctl start ftw-box-firewall.service
systemctl restart polkit
systemctl start ftw-box-net.service
T0=$(date +%s)

log "waiting for the box's network (90 s boot grace + scan)"
for _ in $(seq 1 60); do
  grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)" && break
  sleep 3
done
echo "open after $(( $(date +%s) - T0 )) s"
check "the box's network FTW-TEST is up" bash -c 'grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)"'
check "the AP profile is not saved to disk" sh -c '! grep -rl FTW-TEST /etc/NetworkManager/system-connections/ 2>/dev/null | grep -q .'
journalctl -u ftw-box-net --no-pager -o cat | tail -5

# A Pi's chip can hang with NetworkManager still showing the network.
# Nobody joins here, so after three minutes the box restarts the chip
# with new power. hwsim has no SDIO host; the restart still runs as root
# and loads the driver again.
waitlog() { # pattern seconds [times]
  for _ in $(seq 1 "$2"); do
    [ "$(journalctl -u ftw-box-net -u ftw-box-wifi-reset --no-pager -o cat | grep -c -F "$1")" -ge "${3:-1}" ] && return 0
    sleep 1
  done
  return 1
}
check "the first network went up on a fresh chip" waitlog 'why="the first network goes up on a fresh chip"' 5
log "nobody joins: the box restarts the Wi-Fi chip after 3 minutes"
check "the box restarted the Wi-Fi chip" waitlog 'why="nobody joined' 230
check "the restart ran as root" waitlog "ftw-box-wifi-reset: wlan0 is back" 60 2
check "without an SDIO host only the driver is loaded again" waitlog "no SDIO host for the chip" 5
for _ in $(seq 1 40); do
  grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)" && break
  sleep 2
done
check "the box's network is back after the reset" bash -c 'grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)"'

phone_join() {
  # The phone's own supplicant only: pkill would also hit the box's.
  [ -f /run/phone-wpa.pid ] && kill "$(cat /run/phone-wpa.pid)" 2>/dev/null || true
  sleep 1
  cat > /root/phone.conf <<EOF
ctrl_interface=/run/wpa_supplicant-phone
network={
  ssid="FTW-TEST"
  psk="test-pass-1234"
  key_mgmt=WPA-PSK
}
EOF
  ip netns exec phone ip link set lo up
  ip netns exec phone wpa_supplicant -B -P /run/phone-wpa.pid -i wlan1 -c /root/phone.conf >/dev/null
  for _ in $(seq 1 20); do
    grep -q "SSID: FTW-TEST" <<<"$(ip netns exec phone iw dev wlan1 link)" && break
    sleep 1
  done
  ip netns exec phone ip addr flush dev wlan1
  ip netns exec phone udhcpc -i wlan1 -n -q -t 10 -s /etc/udhcpc/default.script >/dev/null 2>&1 || true
  mkdir -p /etc/netns/phone
  echo "nameserver 10.42.0.1" > /etc/netns/phone/resolv.conf
}
inphone() { ip netns exec phone "$@"; }

log "phone joins FTW-TEST"
phone_join
inphone ip -4 -br addr show wlan1
inphone busybox nslookup captive.apple.com 10.42.0.1 >/dev/null 2>&1 || true
check "ftw-box-net sees the phone on its network" waitlog "a phone is on the box's network" 20
check "the phone got an address from the box" sh -c 'ip netns exec phone ip -4 addr show wlan1 | grep -q "inet 10.42.0."'
# The VM resolves names through its own systemd-resolved, not the netns, so
# ask the box's DNS directly and pin curl to its answer.
boxdns() { ip netns exec phone busybox nslookup -type="${2:-A}" "$1" 10.42.0.1 2>/dev/null | awk '/^Address/ && !/:53$/ {print $2}' | tail -1; }
probe() { local ip; ip=$(boxdns "$1"); ip netns exec phone curl -s -m 5 -o /dev/null -w "%{http_code} %{redirect_url}" --resolve "$1:80:$ip" "http://$1$2"; }
echo "captive.apple.com A = $(boxdns captive.apple.com), AAAA = '$(boxdns captive.apple.com AAAA)'"
check "every name points at the box" sh -c '[ "$(ip netns exec phone busybox nslookup -type=A captive.apple.com 10.42.0.1 2>/dev/null | awk "/^Address/ && !/:53$/ {print \$2}" | tail -1)" = 10.42.0.1 ]'
check "no IPv6 answers leak from upstream" sh -c '! ip netns exec phone busybox nslookup -type=AAAA captive.apple.com 10.42.0.1 2>/dev/null | grep -q "^Address: .*:"'
check "Apple's check is sent to the page" test "$(probe captive.apple.com /hotspot-detect.html)" = "302 http://10.42.0.1/"
check "Android's check is sent to the page" test "$(probe connectivitycheck.gstatic.com /generate_204 | cut -d' ' -f1)" = 302
check "Windows' check is sent to the page" test "$(probe www.msftconnecttest.com /connecttest.txt | cut -d' ' -f1)" = 302
check "the page lists Hemma" sh -c 'ip netns exec phone curl -s http://10.42.0.1/ | grep -q ">Hemma<"'
check "the box forwards nothing" sh -c 'nft list table inet ftw_box | grep -q "policy drop"'

log "phone sends a wrong password for Hemma"
inphone curl -s -o /dev/null -w "%{http_code}\n" --data-urlencode ssid=Hemma --data-urlencode password=fel-losen-123 http://10.42.0.1/join
T1=$(date +%s)
sleep 5
for _ in $(seq 1 40); do
  grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)" && break
  sleep 2
done
echo "back after $(( $(date +%s) - T1 )) s"
check "the box's network came back" bash -c 'grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)"'
check "the refused network is not kept" sh -c '! nmcli -t -f NAME con show | grep -q "^ftw-wifi"'
phone_join
inphone curl -s -H 'Accept-Language: sv' http://10.42.0.1/ | grep -o 'Hemma godtog inte lösenordet[^<]*' || true
check "the page says the password was refused" sh -c 'ip netns exec phone curl -s http://10.42.0.1/ | grep -q "did not accept the password"'

log "phone sends the right password"
inphone curl -s -o /dev/null -w "%{http_code}\n" --data-urlencode ssid=Hemma --data-urlencode password=hemligt123 http://10.42.0.1/join
T2=$(date +%s)
for _ in $(seq 1 40); do
  grep -q " 192.168.50." <<<"$(ip -4 -br addr show wlan0)" && break
  sleep 2
done
echo "joined after $(( $(date +%s) - T2 )) s"
nmcli -t -f NAME,DEVICE con show --active
check "the box is on Hemma" sh -c 'nmcli -t -f NAME,DEVICE con show --active | grep -q "^ftw-wifi Hemma:wlan0"'
BOXIP=$(ip -4 -br addr show wlan0 | awk '{print $3}' | cut -d/ -f1)
echo "box address on Hemma: $BOXIP"
check "the box has a home address" sh -c "echo '$BOXIP' | grep -q '^192.168.50.'"
check "the home profile is saved" sh -c 'ls /etc/NetworkManager/system-connections/ | grep -q "ftw-wifi Hemma"'
check "the saved profile keeps the password from other users" sh -c '[ "$(stat -c %a "/etc/NetworkManager/system-connections/ftw-wifi Hemma.nmconnection")" = 600 ]'
check "port 80 sends ftw.local to FTW" sh -c "[ \"\$(ip netns exec home curl -s -o /dev/null -w '%{redirect_url}' -H 'Host: ftw.local' http://$BOXIP/x)\" = http://ftw.local:8080/x ]"
sleep 20
check "the box's network stays closed on the home network" bash -c '! grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)"'

log "router gone for good: the box reopens its network after 3 minutes"
ip netns exec home pkill hostapd
T3=$(date +%s)
for _ in $(seq 1 120); do
  grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)" && break
  sleep 3
done
echo "reopened after $(( $(date +%s) - T3 )) s"
check "the box's network reopened" bash -c 'grep -qx ftw-setup <<<"$(nmcli -t -f NAME con show --active)"'

log "ftw-box-net log"
journalctl -u ftw-box-net --no-pager -o cat | tail -25
systemctl show ftw-box-net -p User -p NRestarts
echo
if ((fails)); then echo "$fails check(s) failed"; exit 1; fi
echo "All checks passed."
