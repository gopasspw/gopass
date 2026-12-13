package recipients

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMarshal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   []string
		want string
	}{
		{
			want: "foo@bar.com\n",
			in:   []string{"foo@bar.com\n\r"},
		},
		{
			want: "baz@bar.com\nfoo@bar.com\n",
			in:   []string{"baz@bar.com", "foo@bar.com"},
		},
		{
			want: "baz@bar.com\nzab@zab.com\n",
			in:   []string{"baz@bar.com", "zab@zab.com"},
		},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			r := New()
			sort.Strings(tc.in)
			for _, k := range tc.in {
				r.Add(k)
			}
			got := string(r.Marshal())
			assert.Equal(t, tc.want, got, tc.want)
		})
	}
}

func TestUnmarshal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want []string
	}{
		{
			in:   "foo@bar.com",
			want: []string{"foo@bar.com"},
		},
		{
			in:   "foo@bar.com\nbaz@bar.com\n",
			want: []string{"baz@bar.com", "foo@bar.com"},
		},
		{
			in:   "foo@bar.com\r\nbaz@bar.com\r\n",
			want: []string{"baz@bar.com", "foo@bar.com"},
		},
		{
			in:   "foo@bar.com\rbaz@bar.com\r",
			want: []string{"baz@bar.com", "foo@bar.com"},
		},
		{
			in:   "# foo@bar.com\nbaz@bar.com\nzab@zab.com # comment",
			want: []string{"baz@bar.com", "zab@zab.com"},
		},
		{
			in:   "# foo@bar.com\nbaz@bar.com\n# comment\nzab@zab.com\n",
			want: []string{"baz@bar.com", "zab@zab.com"},
		},
		{
			in:   "-foo\nbaz@bar.com\n--bar=baz\n",
			want: []string{"baz@bar.com"},
		},
		{
			in:   "  --foo # comment\nbaz@bar.com\n",
			want: []string{"baz@bar.com"},
		},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			r := Unmarshal([]byte(tc.in))
			sort.Strings(tc.want)

			got := r.IDs()
			sort.Strings(got)

			assert.Equal(t, tc.want, got, tc.in)
		})
	}
}

func TestEndToEnd(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		op   func(r *Recipients) error
		out  string
	}{
		{
			name: "simple",
			in:   "0xDEADBEEF",
			op: func(r *Recipients) error {
				r.Add("0xFEEDBEEF")

				return nil
			},
			out: "0xDEADBEEF\n0xFEEDBEEF\n",
		},
		{
			name: "comments",
			in: `0xDEADBEEF # john doe

# some disabled ones
# 0xFOOBAR

0xFEEDBEEF
`,
			op: func(r *Recipients) error {
				r.Remove("0xFEEDBEEF")

				return nil
			},
			out: `0xDEADBEEF # john doe

# some disabled ones
# 0xFOOBAR

`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := Unmarshal([]byte(tc.in))
			require.NoError(t, tc.op(r))
			buf := r.Marshal()
			assert.Equal(t, tc.out, string(buf))
		})
	}
}

func TestAddInvalid(t *testing.T) {
	t.Parallel()

	r := New()
	for _, in := range []string{"", "   ", "-foo", "--bar", "--bar=baz", "foo\nbar", "foo\rbar", "foo\x1b[2Jbar", "foo\u202ebar"} {
		assert.False(t, r.Add(in), in)
	}
	assert.Empty(t, r.IDs())
}

func TestUnmarshalSkipsFormattingCharacters(t *testing.T) {
	t.Parallel()

	r := Unmarshal([]byte("0xDEADBEEF\n0xFEED\x1b[1A\x1b[2KFACE\nfoo\u202e@bar.com\nbaz@bar.com\t# comment\n"))
	assert.Equal(t, []string{"0xDEADBEEF", "baz@bar.com"}, r.IDs())
}
