package metadata

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// BenchmarkMachineToken compares a cached machine token with a token that the
// storage cannot cache. The gateway and the provider need 1 ms for each call.
// The metric auth/op is the number of Authenticate calls for each Download.
func BenchmarkMachineToken(b *testing.B) {
	const latency = time.Millisecond
	cases := []struct {
		name      string
		ownClient bool // each goroutine uses its own CS3 instance
		mint      func(t testing.TB, r *authRig, n int) string
	}{
		{"cached", false, func(t testing.TB, r *authRig, n int) string { return r.signToken(t, n, 24*time.Hour) }},
		// A token without expiry is never cached. Each goroutine uses its own
		// CS3 instance, so the callers do not share an Authenticate call. This
		// is the old behavior.
		{"uncached", true, func(_ testing.TB, _ *authRig, n int) string { return "opaque-" + strconv.Itoa(n) }},
	}
	for _, c := range cases {
		for _, parallel := range []bool{false, true} {
			name := c.name + "/serial"
			if parallel {
				name = c.name + "/parallel"
			}
			b.Run(name, func(b *testing.B) {
				r := newAuthRig(b, func(r *authRig, n int) string {
					time.Sleep(latency)
					return c.mint(b, r, n)
				})
				r.prov.hook = func(context.Context) error { time.Sleep(latency); return nil }
				ctx := context.Background()
				b.ResetTimer()
				if parallel {
					b.RunParallel(func(pb *testing.PB) {
						cs3 := r.cs3
						if c.ownClient {
							cs3 = NewCS3(r.cs3.gatewayAddr, r.cs3.providerAddr)
							cs3.useSystemUser = true
							cs3.machineAuthAPIKey = r.cs3.machineAuthAPIKey
							cs3.serviceUser = r.cs3.serviceUser
							cs3.now = r.cs3.now
						}
						for pb.Next() {
							if _, err := cs3.Download(ctx, DownloadRequest{Path: "/f"}); err != nil {
								b.Error(err)
								return
							}
						}
					})
				} else {
					for i := 0; i < b.N; i++ {
						if _, err := r.cs3.Download(ctx, DownloadRequest{Path: "/f"}); err != nil {
							b.Fatal(err)
						}
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(r.gw.calls.Load())/float64(b.N), "auth/op")
			})
		}
	}
}
