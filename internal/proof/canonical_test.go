package proof

import (
	"encoding/json"
	"math/rand"
	"testing"
)

func TestCanonicalFollowsRFC8785(t *testing.T) {
	cases := []struct{ in, want string }{
		// the example of the RFC, section 3.2.3 (sorting) and 3.2.2 (primitives)
		{`{"numbers":[333333333.33333329,1E30,4.50,2e-3,0.000000000000000000000000001],"string":"\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/","literals":[null,true,false]}`,
			`{"literals":[null,true,false],"numbers":[333333333.3333333,1e+30,4.5,0.002,1e-27],"string":"€$\u000f\nA'B\"\\\\\"/"}`},
		{`{"\u20ac":"Euro Sign","\r":"Carriage Return","\ufb33":"Hebrew Letter Dalet With Dagesh","1":"One","\ud83d\ude00":"Emoji: Grinning Face","\u0080":"Control","\u00f6":"Latin Small Letter O With Diaeresis"}`,
			"{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"ö\":\"Latin Small Letter O With Diaeresis\",\"€\":\"Euro Sign\",\"😀\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}"},
		{` { "b" : 1 , "a" : [ ] } `, `{"a":[],"b":1}`},
		{`[1e21, 1e20, 123456789012345680000, 0.000001, 0.0000001, -0, 1.0, 100, 5e-324, 1.7976931348623157e308]`,
			`[1e+21,100000000000000000000,123456789012345680000,0.000001,1e-7,0,1,100,5e-324,1.7976931348623157e+308]`},
	}
	for _, c := range cases {
		got, err := Canonical([]byte(c.in))
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if string(got) != c.want {
			t.Errorf("canonical of %s\n got %s\nwant %s", c.in, got, c.want)
		}
	}
	for _, bad := range []string{``, `{"a":1} 2`, `{"a":1e999}`, `{`} {
		if _, err := Canonical([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The same content has the same hash whatever order its keys come in.
func TestHashIsStableUnderKeyOrder(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 300; i++ {
		keys := []string{"model", "tools", "ß", "a", "aa", "A", "é", "😀", "z", "10", "9"}
		val := func() any {
			switch r.Intn(4) {
			case 0:
				return r.Float64() * 1e6
			case 1:
				return r.Intn(1000) - 500
			case 2:
				return []any{"x", r.Intn(9), nil, true}
			}
			return map[string]any{"k": r.Intn(5), "j": "v"}
		}
		m := map[string]any{}
		for _, k := range keys {
			m[k] = val()
		}
		// two encodings of the same content with the keys in different orders
		order := func() []byte {
			perm := r.Perm(len(keys))
			out := []byte("{")
			for n, p := range perm {
				if n > 0 {
					out = append(out, ',', ' ')
				}
				k, _ := json.Marshal(keys[p])
				v, _ := json.Marshal(m[keys[p]])
				out = append(append(append(out, k...), ':'), v...)
			}
			return append(out, '}')
		}
		h1, err1 := HashJSON(order())
		h2, err2 := HashJSON(order())
		if err1 != nil || err2 != nil || h1 != h2 {
			t.Fatalf("round %d: %s %s %v %v", i, h1, h2, err1, err2)
		}
	}
}
