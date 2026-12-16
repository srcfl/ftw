package diskcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// kernelLog remembers the I/O errors seen since Core started. The kernel's
// ring drops old lines, but a disk that failed a read has still failed one.
type kernelLog struct {
	nextSeq uint64
	errors  map[string]ioErrors // by disk
}

type ioErrors struct {
	count int
	last  time.Time
}

// check asks the kernel about the disks that hold paths: the errors ext4
// keeps in the file system itself until a repair, and the I/O errors in the
// kernel log.
func (k *kernelLog) check(paths ...string) result {
	var out result
	var devices []blockDevice
	for _, path := range paths {
		if dev, ok := deviceOf("/sys", path); ok && !slices.Contains(devices, dev) {
			devices = append(devices, dev)
		}
	}
	if len(devices) == 0 {
		// Such as btrfs, or a container's own root.
		out.notChecked = append(out.notChecked, "kernel disk errors: FTW's files are on no plain disk partition")
		return out
	}
	for _, dev := range devices {
		if p, ok := ext4Problem("/sys", dev); ok {
			out.problems = append(out.problems, p)
		}
	}
	if err := k.read(devices); err != nil {
		out.notChecked = append(out.notChecked, "I/O errors in the kernel log: "+err.Error())
	}
	for _, disk := range sortedKeys(k.errors) {
		seen := k.errors[disk]
		out.problems = append(out.problems, Problem{Kind: KindIOError, keys: []string{disk},
			Detail: fmt.Sprintf("The kernel logged %s on %s, last %s.", plural(seen.count, "I/O error"), disk, clock(seen.last))})
	}
	return out
}

// blockDevice is a partition and the disk it is on. A file system on a whole
// disk has the same name in both.
type blockDevice struct{ name, disk string }

func deviceOf(sys, path string) (blockDevice, bool) {
	var st unix.Stat_t
	if path == "" || unix.Stat(path, &st) != nil {
		return blockDevice{}, false
	}
	return blockDeviceAt(sys, unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)))
}

func blockDeviceAt(sys string, major, minor uint32) (blockDevice, bool) {
	dir, err := filepath.EvalSymlinks(filepath.Join(sys, "dev/block", fmt.Sprintf("%d:%d", major, minor)))
	if err != nil {
		return blockDevice{}, false
	}
	dev := blockDevice{name: filepath.Base(dir), disk: filepath.Base(dir)}
	if _, err := os.Stat(filepath.Join(dir, "partition")); err == nil {
		dev.disk = filepath.Base(filepath.Dir(dir))
	}
	return dev, true
}

// ext4Problem reads the error count ext4 stores in its superblock. It
// survives restarts and ends with a repair by e2fsck.
func ext4Problem(sys string, dev blockDevice) (Problem, bool) {
	dir := filepath.Join(sys, "fs/ext4", dev.name)
	count, _ := strconv.Atoi(readLine(filepath.Join(dir, "errors_count")))
	if count <= 0 {
		return Problem{}, false
	}
	last := ""
	if sec, err := strconv.ParseInt(readLine(filepath.Join(dir, "last_error_time")), 10, 64); err == nil && sec > 0 {
		last = ", last " + clock(time.Unix(sec, 0))
	}
	return Problem{Kind: KindFileSystem, keys: []string{dev.name},
		Detail: fmt.Sprintf("The file system on %s has recorded %s%s.", dev.name, plural(count, "error"), last)}, true
}

func readLine(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

// read takes the I/O errors on devices from the kernel log. Reading it needs
// a right on many systems, which a service user may lack.
func (k *kernelLog) read(devices []blockDevice) error {
	fd, err := unix.Open("/dev/kmsg", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, fs.ErrPermission):
		return errors.New("FTW may not read it")
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("there is none here")
	case err != nil:
		return err
	}
	defer unix.Close(fd)
	return k.readRecords(fd, devices, time.Now().Add(-sinceBoot()))
}

// readRecords reads fd to its end. Each read gives one record; EPIPE says the
// ring dropped some and the next read goes on.
func (k *kernelLog) readRecords(fd int, devices []blockDevice, boot time.Time) error {
	buf := make([]byte, 16<<10)
	for {
		n, err := unix.Read(fd, buf)
		switch {
		case errors.Is(err, unix.EAGAIN):
			return nil
		case errors.Is(err, unix.EPIPE), errors.Is(err, unix.EINTR):
			continue
		case err != nil:
			return err
		case n == 0:
			return nil
		}
		k.take(string(buf[:n]), devices, boot)
	}
}

var ioErrorLine = regexp.MustCompile(`I/O error(?:,| on) dev ([^,\s]+)`)

// take counts one record: "<priority>,<sequence>,<microseconds>,<flags>;text".
func (k *kernelLog) take(record string, devices []blockDevice, boot time.Time) {
	head, text, ok := strings.Cut(record, ";")
	fields := strings.Split(head, ",")
	if !ok || len(fields) < 3 {
		return
	}
	seq, seqErr := strconv.ParseUint(fields[1], 10, 64)
	micros, timeErr := strconv.ParseInt(fields[2], 10, 64)
	if seqErr != nil || timeErr != nil || seq < k.nextSeq {
		return
	}
	k.nextSeq = seq + 1
	text, _, _ = strings.Cut(text, "\n")
	match := ioErrorLine.FindStringSubmatch(text)
	if match == nil {
		return
	}
	for _, dev := range devices {
		if match[1] != dev.name && match[1] != dev.disk {
			continue
		}
		if k.errors == nil {
			k.errors = map[string]ioErrors{}
		}
		seen := k.errors[dev.disk]
		seen.count++
		seen.last = boot.Add(time.Duration(micros) * time.Microsecond)
		k.errors[dev.disk] = seen
		return
	}
}

// sinceBoot is on the clock the kernel stamps its log with. The monotonic
// clock follows NTP and is minutes off after two months.
func sinceBoot() time.Duration {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC_RAW, &ts) != nil {
		return 0
	}
	return time.Duration(ts.Nano())
}

func clock(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
