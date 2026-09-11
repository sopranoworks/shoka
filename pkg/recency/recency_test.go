package recency

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func at(y int, mo time.Month, d, h, mi, se int) time.Time {
	return time.Date(y, mo, d, h, mi, se, 0, time.UTC)
}

// TestALaterInstantSortsFirst is the whole reason the key is what it is: bbolt walks a
// range ascending, so "newest first" has to be an ascending order over something.
func TestALaterInstantSortsFirst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALaterInstantSortsFirst")()
	older := At(at(2024, 6, 1, 12, 0, 0))
	newer := At(at(2026, 8, 19, 12, 0, 0))
	require.Less(t, newer.Key(), older.Key(), "the later instant produces the smaller key")

	// Down to the second, which is the precision git persists.
	a := At(at(2026, 8, 19, 12, 0, 1))
	b := At(at(2026, 8, 19, 12, 0, 2))
	require.Less(t, b.Key(), a.Key())
	require.Equal(t, a.Key(), At(at(2026, 8, 19, 12, 0, 1)).Key(), "the same instant, the same key")
}

// TestEveryKeyIsTheDeclaredWidth: the path in a posting key begins at a fixed offset for
// every reader, and that is only true if no key this module can produce is a different
// length. The index is TOLD this number; it does not check it against one of its own.
func TestEveryKeyIsTheDeclaredWidth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryKeyIsTheDeclaredWidth")()
	for _, o := range []Order{
		Unlanded(),
		Order{},
		At(at(1970, 1, 1, 0, 0, 0)),
		At(at(2026, 8, 19, 14, 30, 5)),
		At(at(9999, 12, 31, 23, 59, 59)),
		At(at(1, 1, 1, 0, 0, 0)),
		At(time.Time{}),
		At(at(2026, 8, 19, 14, 30, 5).In(time.FixedZone("east", 9*3600))),
	} {
		require.Len(t, o.Key(), KeyLen, "%q", o.Key())
		require.Empty(t, strings.Trim(o.Key(), "0123456789"), "digits only: %q", o.Key())
	}
}

// TestAnUnlandedDocumentSortsBeforeEveryLandedOne is half the decision about a document
// with no landed commit. It is the newest thing in the corpus, because the state it
// actually occupies in a healthy store is the window between its write and its commit.
func TestAnUnlandedDocumentSortsBeforeEveryLandedOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnlandedDocumentSortsBeforeEveryLandedOne")()
	u := Unlanded()
	require.False(t, u.Landed())
	require.True(t, At(at(2026, 8, 19, 0, 0, 0)).Landed())
	for _, o := range []Order{
		At(at(9999, 12, 31, 23, 59, 59)),
		At(at(2026, 8, 19, 14, 30, 5)),
		At(at(1, 1, 1, 0, 0, 0)),
		// clamped to the earliest renderable instant, and so is anything before it
		At(time.Time{}),
		At(at(1, 1, 1, 0, 0, 0).Add(-time.Hour)),
	} {
		require.Less(t, u.Key(), o.Key(), "unlanded sorts before %q", o.Key())
	}
	require.Equal(t, Unlanded().Key(), Order{}.Key(), "the zero value IS the unlanded document")
}

// TestAnUnlandedDocumentIsInsideNoRange is the other half, and it is the SAME comparison
// the posting cursor makes rather than a second rule: the widest range a label pair can
// name still starts after the unlanded key.
func TestAnUnlandedDocumentIsInsideNoRange(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnlandedDocumentIsInsideNoRange")()
	widest := RangeOf(EarliestLabel, LatestLabel)
	lo, hi := widest.Bounds()
	require.Less(t, Unlanded().Key(), lo, "the widest range begins after the unlanded key")
	require.False(t, widest.Holds(Unlanded()))
	require.True(t, widest.Holds(At(at(2026, 8, 19, 0, 0, 0))))
	require.True(t, widest.Holds(At(at(1, 1, 1, 0, 0, 0))))
	require.True(t, widest.Holds(At(at(9999, 12, 31, 23, 59, 59))))
	require.Less(t, lo, hi)

	// The unset range is the whole corpus, including a document that never landed.
	whole := RangeOf("", "")
	require.False(t, whole.Set())
	l, h := whole.Bounds()
	require.Equal(t, "", l)
	require.Equal(t, "", h)
	require.True(t, whole.Holds(Unlanded()))
}

// TestTheEndsSwap: the keys descend as the instants ascend, so the range's LATEST date is
// where the walk STARTS. Getting this backwards produces an empty walk, not a wrong one,
// which is why it is pinned rather than left to the reader.
func TestTheEndsSwap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheEndsSwap")()
	r := RangeOf("2025-01-01", "2025-12-31")
	lo, hi := r.Bounds()
	require.True(t, r.Set())
	require.Equal(t, At(at(2025, 12, 31, 23, 59, 59)).Key(), lo, "lo is the range's LATEST second")
	require.Equal(t, At(at(2025, 1, 1, 0, 0, 0)).Key(), hi, "hi is its EARLIEST")
	require.Less(t, lo, hi)

	// Both labels name whole days: the first second of `from` and the last of `to`.
	require.True(t, r.Holds(At(at(2025, 1, 1, 0, 0, 0))))
	require.True(t, r.Holds(At(at(2025, 12, 31, 23, 59, 59))))
	require.False(t, r.Holds(At(at(2024, 12, 31, 23, 59, 59))))
	require.False(t, r.Holds(At(at(2026, 1, 1, 0, 0, 0))))
}

// TestAnOpenEndIsFilled: an absent end is not a sentinel downstream. It is the
// corresponding end of what this key can express, decided here and nowhere else.
func TestAnOpenEndIsFilled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnOpenEndIsFilled")()
	from := RangeOf("2025-01-01", "")
	full := RangeOf("2025-01-01", LatestLabel)
	require.Equal(t, full, from)

	to := RangeOf("", "2025-12-31")
	require.Equal(t, RangeOf(EarliestLabel, "2025-12-31"), to)
	require.True(t, to.Holds(At(at(1, 1, 1, 0, 0, 0))))
	require.False(t, to.Holds(Unlanded()))
}

// TestALabelThisModuleCannotPlaceIsNotALabel: the door asks this rather than restating it,
// so a range end that could not become a bound is refused before anything downstream sees
// it.
func TestALabelThisModuleCannotPlaceIsNotALabel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALabelThisModuleCannotPlaceIsNotALabel")()
	for _, good := range []string{EarliestLabel, LatestLabel, "2026-08-19", "1970-01-01"} {
		require.True(t, ValidLabel(good), good)
	}
	for _, bad := range []string{"", "2026-8-19", "20260819", "2026-13-01", "2026-00-01",
		"2026-08-32", "2026-08-00", "0000-01-01", "10000-01-01", "2026/08/19", "abcd-ef-gh"} {
		require.False(t, ValidLabel(bad), bad)
	}
}

// TestNothingOutsideCanDeriveAnOrder is the mechanism, asserted where it can be: the only
// order another package can produce without calling At is the zero value, and the zero
// value is the unlanded document — a defined position, not an unexamined state.
func TestNothingOutsideCanDeriveAnOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingOutsideCanDeriveAnOrder")()
	var zero Order
	require.Equal(t, unlandedKey, zero.Key())
	require.Equal(t, zero.Key(), zero.String())
	// The field is unexported and there is no exported conversion to Order, so
	//     recency.Order{key: "..."}   -- a compile error outside this package
	//     recency.Order("...")        -- no such conversion
	// are the two forms that would fabricate one, and neither compiles. That is a
	// compile-time claim and it is made in the report; what is checkable here is that
	// the type has exactly one field and that it is unexported, so there is no second
	// writer inside the package either.
	ty := reflect.TypeOf(Order{})
	require.Equal(t, 1, ty.NumField())
	require.False(t, ty.Field(0).IsExported())
}
