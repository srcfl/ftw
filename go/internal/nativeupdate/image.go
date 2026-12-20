package nativeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// WithdrawnVar names the releases boxes are taken off, separated by spaces or
// commas. Whoever runs a fleet sets it together with an image that carries an
// older release. See TakeImage.
const WithdrawnVar = "FTW_WITHDRAWN"

// Withdrawn reads WithdrawnVar's value. unknown holds the words that name no
// release; they change nothing.
func Withdrawn(value string) (tags, unknown []string) {
	for _, word := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if ValidTag(word) {
			tags = append(tags, word)
		} else {
			unknown = append(unknown, word)
		}
	}
	return tags, unknown
}

// TakeImage brings the release a container image carries into the slots and
// returns a line for the log. dir holds the package as the image downloaded
// it: ftw-linux-<arch>.tar.gz, its .sha256 and its release-version.json.
//
// The first start installs that release and makes it current. After that an
// image release newer than the current one is staged as next, so a rebuild
// with a newer FTW_VERSION goes through the same trial and fallback as
// `ftw update`. An image release that is current, pending, the previous one,
// failed here before or older changes nothing: the box may have updated
// itself past its image, and only the slots know that.
//
// withdrawn takes a fleet back from a bad release. A box that runs one of
// them stages the image's release though it is older, through the same trial
// and fallback. Only the release a box runs counts, so one that has moved on
// to a later release is left alone, and nothing has to be remembered. An
// image never brings a withdrawn release to a box that runs another.
func (m Manager) TakeImage(ctx context.Context, dir string, withdrawn ...string) (string, error) {
	tag, err := imageTag(dir)
	if err != nil {
		return "", err
	}
	archive := filepath.Join(dir, "ftw-linux-"+runtime.GOARCH+".tar.gz")
	checksum := archive + ".sha256"
	state, err := m.Read()
	if errors.Is(err, os.ErrNotExist) {
		if err := m.InstallArchive(ctx, tag, archive, checksum); err != nil {
			return "", err
		}
		if err := m.Init(tag); err != nil {
			return "", err
		}
		return "installed " + tag + " from the image", nil
	}
	if err != nil {
		return "", err
	}
	if slices.Contains(withdrawn, state.Next) {
		// An update to it was on its way when it was withdrawn.
		if err := m.CancelPrepared(state.Next); err != nil {
			return "", err
		}
		state.Next = ""
	}
	back := slices.Contains(withdrawn, state.Current)
	switch {
	case tag == state.Current || tag == state.Next || tag == state.Trial:
		return "", nil
	case tag == state.LastFailed:
		return fmt.Sprintf("the image's %s failed here before; %s stays", tag, state.Current), nil
	case slices.Contains(withdrawn, tag):
		return fmt.Sprintf("the image's %s is withdrawn; %s stays", tag, state.Current), nil
	case back:
		// Any release but the one the box is on.
	case !newerTag(tag, state.Current):
		return fmt.Sprintf("the image's %s is older than %s, which stays", tag, state.Current), nil
	case tag == state.Previous:
		return fmt.Sprintf("this box went back from the image's %s; %s stays", tag, state.Current), nil
	}
	// The archive is already on disk, but its unpacked copy shares the disk
	// with the data. Refuse as an update from the network would.
	if err := m.CheckSpace(state.Current); err != nil {
		return "", err
	}
	if err := m.InstallArchive(ctx, tag, archive, checksum); err != nil {
		return "", err
	}
	if err := m.Prepare(tag); err != nil {
		return "", err
	}
	if back {
		return fmt.Sprintf("%s is withdrawn; staged %s from the image; it starts once as a trial", state.Current, tag), nil
	}
	return "staged " + tag + " from the image; it starts once as a trial", nil
}

func imageTag(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, packageVersionFile))
	if err != nil {
		return "", fmt.Errorf("image release: %w", err)
	}
	var version packageVersion
	if err := json.Unmarshal(data, &version); err != nil {
		return "", fmt.Errorf("image release: %w", err)
	}
	if !ValidTag(version.Version) {
		return "", fmt.Errorf("image release has invalid tag %q", version.Version)
	}
	return version.Version, nil
}

// newerTag reports whether release a comes after release b. Both are valid
// tags; a stable release comes after each of its betas.
func newerTag(a, b string) bool {
	x, y := tagOrder(a), tagOrder(b)
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func tagOrder(tag string) [4]uint64 {
	parts := releaseTag.FindStringSubmatch(tag)
	var order [4]uint64
	if parts == nil {
		return order
	}
	for i := range order {
		if parts[i+1] == "" {
			order[i] = ^uint64(0) // stable: after every beta
			continue
		}
		order[i], _ = strconv.ParseUint(parts[i+1], 10, 64)
	}
	return order
}
