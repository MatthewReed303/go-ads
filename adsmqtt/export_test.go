// SPDX-License-Identifier: MIT

package adsmqtt

import "time"

// WithEventsPatience returns the configuration with another time than EventsPatience.
func (c Config) WithEventsPatience(d time.Duration) Config {
	c.eventsPatience = d
	return c
}

// WithLogClock returns the configuration with another clock for what is logged once a second.
func (c Config) WithLogClock(now func() time.Time) Config {
	c.logClock = now
	return c
}
