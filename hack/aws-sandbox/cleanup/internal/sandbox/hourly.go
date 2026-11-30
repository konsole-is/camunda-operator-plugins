/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sandbox

import (
	"context"
	"time"
)

// HourlyPass is one pass of the function cpo-sandbox-sweep: both sweeps, with
// the ages of sweep-rules.json. It waits for nothing. A resource that is not
// ready yet goes in a later pass.
func HourlyPass(ctx context.Context, clients Clients, env Env, now time.Time, log func(line string)) error {
	p := &Pass{Clients: clients, Env: env, Log: log}
	p.SweepEKS(ctx, OlderThan(rules.OlderThanHours.EKSSweep, now))
	p.SweepAccount(ctx, OlderThan(rules.OlderThanHours.Sweep, now))
	return p.Done()
}
