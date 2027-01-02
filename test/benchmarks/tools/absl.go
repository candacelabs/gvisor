// Copyright 2027 The gVisor Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tools

import (
	"encoding/json"
	"fmt"
	"time"
)

type metricReporter interface {
	ReportMetric(float64, string)
}

// ReportABSLDev checks a complete set of guest timings before reporting any
// of them. The guest measures nanoseconds; the benchmark reports milliseconds.
func ReportABSLDev(b metricReporter, output string) error {
	var durations map[string]time.Duration
	if err := json.Unmarshal([]byte(output), &durations); err != nil {
		return err
	}
	names := []string{"clean", "noop", "git_status", "git_grep", "incremental", "test"}
	for _, name := range names {
		if durations[name] <= 0 {
			return fmt.Errorf("missing or invalid %s duration", name)
		}
	}
	for _, name := range names {
		b.ReportMetric(float64(durations[name])/float64(time.Millisecond), name+".ms")
	}
	return nil
}
