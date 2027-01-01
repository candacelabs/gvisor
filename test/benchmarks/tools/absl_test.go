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
	"testing"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
)

func TestABSLDev(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Abseil benchmark metrics")
}

var _ = ginkgo.Describe("ReportABSLDev", func() {
	ginkgo.It("reports one millisecond value per command, including fractions", func() {
		reporter := NewMockMetricReporter(gomock.NewController(ginkgo.GinkgoT()))
		reporter.EXPECT().ReportMetric(5967.469266, "clean.ms")
		reporter.EXPECT().ReportMetric(131.125185, "noop.ms")
		reporter.EXPECT().ReportMetric(27.818051, "git_status.ms")
		reporter.EXPECT().ReportMetric(3.94536, "git_grep.ms")
		reporter.EXPECT().ReportMetric(782.382972, "incremental.ms")
		reporter.EXPECT().ReportMetric(254.202074, "test.ms")
		gomega.Expect(ReportABSLDev(reporter, `{
			"clean":5967469266, "noop":131125185, "git_status":27818051,
			"git_grep":3945360, "incremental":782382972, "test":254202074
		}`)).To(gomega.Succeed())
	})

	ginkgo.DescribeTable("rejects invalid timings before publishing any metrics", func(output string) {
		gomega.Expect(ReportABSLDev(nil, output)).To(gomega.HaveOccurred())
	},
		ginkgo.Entry("truncated JSON", `{"clean":`),
		ginkgo.Entry("missing test", `{"clean":1,"noop":2,"git_status":3,"git_grep":4,"incremental":5}`),
		ginkgo.Entry("nonpositive time", `{"clean":1,"noop":0,"git_status":3,"git_grep":4,"incremental":5,"test":6}`),
	)
})
