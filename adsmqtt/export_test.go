// SPDX-License-Identifier: MIT

package adsmqtt

import "time"

// WithEventsPatience returns the configuration with another time than EventsPatience.
func (c Config) WithEventsPatience(d time.Duration) Config {
	c.eventsPatience = d
	return c
}
