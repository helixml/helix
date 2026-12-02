package types

import "testing"

func TestPromptDeliveryFlags(t *testing.T) {
	cases := []struct {
		delivery         PromptDelivery
		interrupt, steer bool
	}{
		{PromptDeliveryQueue, false, false},
		{PromptDeliverySteer, false, true},
		{PromptDeliveryInterrupt, true, false},
	}
	for _, c := range cases {
		interrupt, steer, err := c.delivery.Flags()
		if err != nil || interrupt != c.interrupt || steer != c.steer {
			t.Errorf("%q: got interrupt=%v steer=%v err=%v", c.delivery, interrupt, steer, err)
		}
	}
	if _, _, err := PromptDelivery("").Flags(); err == nil {
		t.Error("empty delivery must be rejected")
	}
	if PromptDeliveryFromInterrupt(true) != PromptDeliveryInterrupt || PromptDeliveryFromInterrupt(false) != PromptDeliveryQueue {
		t.Error("PromptDeliveryFromInterrupt maps wrongly")
	}
}
