package app

import (
	"reflect"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
)

func TestExecutorBinaries(t *testing.T) {
	cases := []struct {
		name     string
		executor string
		goos     string
		want     [][]string
	}{
		{name: "fake", executor: domain.ExecutorFake, goos: "linux", want: nil},
		{name: "herdr", executor: domain.ExecutorHerdr, goos: "linux", want: [][]string{{"herdr"}}},
		{name: "herdr-core", executor: domain.ExecutorHerdrcore, goos: "linux", want: [][]string{{"hc"}}},
		{name: "herdr-app", executor: domain.ExecutorHerdrapp, goos: "linux", want: [][]string{{"hc"}, {"herdr-app"}}},
		{name: "orca linux", executor: domain.ExecutorOrca, goos: "linux", want: [][]string{{"orca-ide"}}},
		{name: "orca darwin", executor: domain.ExecutorOrca, goos: "darwin", want: [][]string{{"orca", "orca-ide"}}},
		{name: "orca windows", executor: domain.ExecutorOrca, goos: "windows", want: [][]string{{"orca", "orca-ide"}}},
		{name: "unknown executor", executor: "unknown", goos: "linux", want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := executorBinaries(tc.executor, tc.goos)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("executorBinaries(%q, %q) = %v, want %v", tc.executor, tc.goos, got, tc.want)
			}
		})
	}
}
