package resolver

import "testing"

func TestDistinctiveStreetName(t *testing.T) {
	for key, want := range map[string]bool{"LOS OLMOS": true, "4": false, "F": false, "PRINCIPAL": false, "12 DE MAYO": true, "LAS": false} {
		if got := distinctive(key); got != want {
			t.Errorf("distinctive(%q) = %v, se esperaba %v", key, got, want)
		}
	}
}
