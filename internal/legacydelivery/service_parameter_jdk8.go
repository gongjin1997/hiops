// JDK 8 root casing and UTF-16 mapping equality are verified by materials in
// liveops-reconstruction/reports/async-audit/parameter-unicode/jdk8-service-keys.
// See licenses/openjdk8-service-keys/NOTICE.md for upstream data and rule credits.
package legacydelivery

import (
	"sort"
	"strings"
	"unicode/utf16"
)

// ExcelServiceParamListener and DeployParameterUtil lowercase the complete
// formatted key with Locale.ROOT. The separator is part of the original key.
func serviceParameterDedupKey(mapping, name string) string {
	return java8RootLower(mapping + "_" + name)
}

// DeployParameterUtil uses String.equalsIgnoreCase to select a mapping. In
// Java 8 the comparison folds each UTF-16 unit; supplementary letters retain
// their original case here, even though root lowercase maps them.
func templateMappingFold(mapping string) string {
	return strings.Map(func(r rune) rune {
		return java8CaseAt(java8FoldCase[:], r)
	}, mapping)
}

type java8CaseSpan struct{ first, last, step, delta rune }
type java8RuneSpan struct{ first, last rune }
type java8CategorySpan struct {
	last     rune
	category int8
}

func java8CaseAt(spans []java8CaseSpan, r rune) rune {
	if r < 128 {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	i := sort.Search(len(spans), func(i int) bool { return spans[i].last >= r })
	if i < len(spans) {
		span := spans[i]
		if r >= span.first && (r-span.first)%span.step == 0 {
			return r + span.delta
		}
	}
	return r
}

func java8RootLower(text string) string {
	if strings.IndexFunc(text, func(r rune) bool { return r >= 128 }) < 0 {
		return strings.ToLower(text)
	}
	var units []uint16
	if strings.ContainsRune(text, 'Σ') {
		units = utf16.Encode([]rune(text))
	}
	var lowered strings.Builder
	lowered.Grow(len(text))
	position := 0
	for _, r := range text {
		switch {
		case r == 'İ':
			lowered.WriteString("i\u0307")
		case r == 'Σ' && java8FinalSigma(units, position):
			lowered.WriteRune('ς')
		default:
			lowered.WriteRune(java8CaseAt(java8LowerCase[:], r))
		}
		position += utf16.RuneLen(r)
	}
	return lowered.String()
}

func java8HasCase(r rune) bool {
	i := sort.Search(len(java8Cased), func(i int) bool { return java8Cased[i].last >= r })
	return i < len(java8Cased) && r >= java8Cased[i].first
}

// The Java 8 final-casing rule walks both ways, calling isBoundary at each
// UTF-16 index visited. Sequential word segmentation differs when following
// starts in the second unit of a supplementary character.
func java8FinalSigma(text []uint16, position int) bool {
	words := java8WordCursor{text: text, cached: -1}
	for index := position; !words.boundary(index); {
		r, start := java8RuneBefore(text, index)
		if java8HasCase(r) {
			for next := position + 1; next < len(text) && !words.boundary(next); {
				r, size := java8RuneAt(text, next)
				if java8HasCase(r) {
					return false
				}
				next += size
			}
			return true
		}
		index = start
	}
	return false
}

const java8IteratorDone = '\uffff'

func java8RuneAt(text []uint16, i int) (rune, int) {
	if i >= len(text) {
		return java8IteratorDone, 1
	}
	r := rune(text[i])
	if i+1 < len(text) && 0xd800 <= r && r <= 0xdbff {
		low := rune(text[i+1])
		if 0xdc00 <= low && low <= 0xdfff {
			return utf16.DecodeRune(r, low), 2
		}
	}
	return r, 1
}

func java8RuneBefore(text []uint16, i int) (rune, int) {
	if i == 0 {
		return java8IteratorDone, 0
	}
	i--
	r := rune(text[i])
	if i > 0 && 0xdc00 <= r && r <= 0xdfff {
		high := rune(text[i-1])
		if 0xd800 <= high && high <= 0xdbff {
			return utf16.DecodeRune(high, r), i - 1
		}
	}
	return r, i
}

func java8Category(r rune) int {
	i := sort.Search(len(java8WordCategory), func(i int) bool { return java8WordCategory[i].last >= r })
	return int(java8WordCategory[i].category)
}

type java8WordCursor struct {
	text          []uint16
	index, cached int
}

func (w *java8WordCursor) boundary(index int) bool {
	if index == 0 {
		return true
	}
	offset := index - 1
	w.index = offset
	nearby := w.cached
	if offset == 0 {
		nearby = w.forward()
	} else {
		if nearby >= offset || nearby < 0 {
			nearby = w.backtrack()
		} else {
			w.index = nearby
		}
		for nearby >= 0 && nearby <= offset {
			nearby = w.forward()
		}
	}
	w.cached = nearby
	return nearby == index
}

func (w *java8WordCursor) nextIndex() int {
	_, size := java8RuneAt(w.text, w.index)
	return min(w.index+size, len(w.text))
}

func (w *java8WordCursor) next() rune {
	i := w.nextIndex()
	if i == len(w.text) {
		return java8IteratorDone
	}
	w.index = i
	r, _ := java8RuneAt(w.text, i)
	return r
}

// Find the next boundary using the root-locale word transition tables.
func (w *java8WordCursor) forward() int {
	if w.index == len(w.text) {
		return -1
	}
	result, lookahead, state := w.nextIndex(), 0, 1
	r, _ := java8RuneAt(w.text, w.index)
	for r != java8IteratorDone && state != 0 {
		if category := java8Category(r); category >= 0 {
			state = int(java8WordForward[state*java8WordCategoryCount+category])
		}
		switch java8WordStateFlags[state] {
		case 1:
			result = w.nextIndex()
		case 2:
			lookahead = w.nextIndex()
		case 3:
			result = lookahead
		}
		r = w.next()
	}
	if r == java8IteratorDone && lookahead == len(w.text) {
		result = lookahead
	}
	w.index = result
	return result
}

// Find a safe point from which following can scan forward to the offset.
func (w *java8WordCursor) backtrack() int {
	state, category, prior := 1, 0, 0
	r, _ := java8RuneAt(w.text, w.index)
	for r != java8IteratorDone && state != 0 {
		prior, category = category, java8Category(r)
		if category >= 0 {
			state = int(java8WordBackward[state*java8WordCategoryCount+category])
		}
		r, w.index = java8RuneBefore(w.text, w.index)
	}
	if r != java8IteratorDone {
		w.next()
		if prior >= 0 {
			w.next()
		}
	}
	return w.index
}
