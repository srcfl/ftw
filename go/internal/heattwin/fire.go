package heattwin

import (
	"fmt"
	"math"
	"slices"
)

// A fire in a stove is heat no reading tells of. One room rises fast and
// another hardly follows, and its heat then lingers in all of them. When the
// heating starts again after a stop the rooms rise alike, and that is no fire.
// The figures are from one house with a stove and floor heating.
const (
	fireRise   = 1.5 // °C in an hour, in the room with the stove
	fireBeside = .4  // the most of it that the room that follows least has
	fireSun    = .2  // of the most sun seen; a sunny room rises too
	fireMin    = 12 * 4
	fireMax    = 16 * 4
	fireFlat   = .2 // °C in two hours: the rooms have stopped cooling
)

// markFires flags the quarters that a fire warmed the house, so that they
// teach nothing. It looks at the water-heated rooms and at Spec.Stove, and
// needs two of them. The quarters from the hour it began until the rooms no
// longer cool are flagged, 12 to 16 hours after the warmest.
func (d *data) markFires(spec Spec) {
	var rooms [][]float64
	for _, z := range spec.Loops {
		rooms = append(rooms, d.rawOf(fmt.Sprintf("l%d", z.Zone)))
	}
	if len(rooms) == 0 {
		return
	}
	all := rooms
	if spec.Stove != "" {
		all = append(slices.Clone(rooms), d.rawOf("stove"))
	}
	sun := d.get("sun")
	most := 0.0
	for i := 4; i < d.n; {
		for _, v := range sun[i-4 : i+1] { // only what was known by then
			most = max(most, v)
		}
		r := -1
		for j := range all {
			if rise := all[j][i] - all[j][i-4]; rise >= fireRise && (r < 0 || rise > all[r][i]-all[r][i-4]) {
				r = j
			}
		}
		if r < 0 || (most > 0 && mean(sun, i-4, i+1) > fireSun*most) {
			i++
			continue
		}
		stove, least := all[r], math.Inf(1)
		for j := range rooms {
			if rise := rooms[j][i] - rooms[j][i-4]; j != r && rise < least {
				least = rise
			}
		}
		if least > fireBeside*(stove[i]-stove[i-4]) {
			i++
			continue
		}
		top := i
		for top+1 < d.n && top-i < 24 && stove[top+1] >= stove[top]-.05 {
			top++
		}
		end := top + fireMin
		for end < min(d.n, top+fireMax) && slices.ContainsFunc(all, func(a []float64) bool { return a[end-8]-a[end] >= fireFlat }) {
			end++
		}
		flag := d.flag["fire"]
		if flag == nil {
			flag = make([]bool, d.n)
			d.flag["fire"] = flag
		}
		for q := i - 4; q < min(end, d.n); q++ {
			flag[q] = true
		}
		i = end
	}
}
