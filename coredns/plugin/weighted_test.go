package kuadrant

import (
	"testing"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
)

func TestWeightedRRSet_GetTopRRWithNoPositiveWeight(t *testing.T) {
	a1, _ := dns.NewRR("lb.example.com. 60 IN A 1.1.1.1")
	a2, _ := dns.NewRR("lb.example.com. 60 IN A 2.2.2.2")

	for name, rrs := range map[string][]weightedRR{
		"one record":  {{a1, 0}},
		"all records": {{a1, 0}, {a2, 0}},
		"negative":    {{a1, -5}, {a2, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				rr := newWeightedRRSet(rrs).getTopRR()
				assert.NotNil(t, rr)
			})
		})
	}
}

func TestWeightedRRSet_GetTopRRSkipsNegativeWeights(t *testing.T) {
	a1, _ := dns.NewRR("lb.example.com. 60 IN A 1.1.1.1")
	a2, _ := dns.NewRR("lb.example.com. 60 IN A 2.2.2.2")

	for range 50 {
		rr := newWeightedRRSet([]weightedRR{{a1, -5}, {a2, 3}}).getTopRR()
		assert.Equal(t, a2.String(), (*rr).String())
	}
}
