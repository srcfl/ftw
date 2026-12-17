package state

import (
	"context"
	"testing"
	"time"
)

// Core books the observed consumer only while it knows Home use. A ledger
// bucket without that record has unknown Home use, not zero; a known 0 W
// still leaves a record.
func TestLedgerFlowBucketsMarkUnknownHomeUse(t *testing.T) {
	s := freshStore(t)
	base := time.Now().UTC().Truncate(24 * time.Hour).UnixMilli()
	meter := HardwareEnergyAssetID("maker:meter", AssetGridMeter)
	for i := int64(0); i <= 90; i++ {
		at := base + i*10000
		grid := 1000.0
		obs := []EnergyObservation{
			ledgerObservation(meter, AssetGridMeter, FlowGridImport, at, nil, energyPtr(grid)),
			ledgerObservation(meter, AssetGridMeter, FlowGridExport, at, nil, energyPtr(0)),
		}
		switch {
		case i <= 30: // bucket 0: a 1 kW house
			obs = append(obs, EnergyObservation{AssetID: ObservedConsumerAssetID, AssetKind: AssetObservedConsumer, Label: "Observed load", ReadOnly: true, Flow: FlowConsumerUse, AtMs: at, PowerW: energyPtr(1000)})
		case i <= 60: // bucket 1: Home use unknown
		default: // bucket 2: Home use known to be 0 W
			obs = append(obs, EnergyObservation{AssetID: ObservedConsumerAssetID, AssetKind: AssetObservedConsumer, Label: "Observed load", ReadOnly: true, Flow: FlowConsumerUse, AtMs: at, PowerW: energyPtr(0)})
		}
		if err := s.RecordTickWithOptionalHistory(nil, nil, obs); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LedgerFlowBuckets(context.Background(), base, base+3*EnergyLedgerBucketMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("buckets = %+v, want 3", got)
	}
	for i, want := range []bool{false, true, false} {
		if got[i].LoadUnknown != want {
			t.Fatalf("bucket %d LoadUnknown = %v, want %v: %+v", i, got[i].LoadUnknown, want, got[i])
		}
		if got[i].ImportWh <= 0 {
			t.Fatalf("bucket %d lost its import: %+v", i, got[i])
		}
	}
	near(t, "known Home use", got[0].LoadWh, 1000.0*300/3600)
	near(t, "known zero Home use", got[2].LoadWh, 0)
}
