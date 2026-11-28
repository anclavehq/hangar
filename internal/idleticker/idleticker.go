package idleticker

import "time"

type Ticker struct {
	period time.Duration
	ticker *time.Ticker
	wake   chan struct{}
	armed  bool
}

func New(period time.Duration) *Ticker {
	ticker := time.NewTicker(period)
	ticker.Stop()

	return &Ticker{period: period, ticker: ticker, wake: make(chan struct{}, 1)}
}

func (t *Ticker) Notify() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *Ticker) Woken() <-chan struct{} {
	return t.wake
}

func (t *Ticker) C(hasWork bool) <-chan time.Time {
	if !hasWork {
		if t.armed {
			t.ticker.Stop()
			t.armed = false
		}
		return nil
	}

	if !t.armed {
		t.ticker.Reset(t.period)
		t.armed = true
	}
	return t.ticker.C
}

func (t *Ticker) Stop() {
	t.ticker.Stop()
	t.armed = false
}
