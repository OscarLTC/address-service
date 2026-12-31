package resolver

import "testing"

func TestDistinctiveStreetName(t *testing.T) {
	for key, want := range map[string]bool{"LOS OLMOS": true, "4": false, "F": false, "PRINCIPAL": false, "12 DE MAYO": true, "LAS": false} {
		if got := distinctive(key); got != want {
			t.Errorf("distinctive(%q) = %v, se esperaba %v", key, got, want)
		}
	}
}

func TestCodedBlock(t *testing.T) {
	for code, want := range map[string]bool{"G45": true, "163A": true, "21": true, "LL7": true, "A": false, "7": false, "A1B": false} {
		if got := reCodedBlock.MatchString(code); got != want {
			t.Errorf("reCodedBlock(%q) = %v, se esperaba %v", code, got, want)
		}
	}
}
