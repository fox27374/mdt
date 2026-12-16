package main

import (
	"context"
	"log"
	"net"
	"sync"
	"time"

	"gnmic-monitor/kube"
)

// gnmicAPIPort is the gnmic API port (k8s/gnmic.yaml containerPort 8800, the compose service port too).
const gnmicAPIPort = "8800"

// staticCollectors returns the collectors from COLLECTORS, the same list on every poll.
func staticCollectors(cols []Collector) func() []Collector {
	return func() []Collector { return cols }
}

// podCollectors returns the running gnmic pods that match the selector, read on every call. A pod's name is its
// gnmic instance name (k8s/gnmic.yaml sets GNMIC_INSTANCE_NAME to $(POD_NAME)), so consul and the collector checks
// match it. A failed list keeps the last list. The result is shared by the pollers, so access is locked.
func podCollectors(kc *kube.Client, selector string) func() []Collector {
	var mu sync.Mutex
	var last []Collector
	return func() []Collector {
		mu.Lock()
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pods, err := kc.ListPods(ctx, selector)
		if err != nil {
			log.Printf("list collector pods (%s): %v", selector, err)
			return last
		}
		cols := []Collector{}
		for _, p := range pods {
			if p.Status.Phase == "Running" && p.Status.PodIP != "" {
				cols = append(cols, Collector{Name: p.Metadata.Name, URL: "http://" + net.JoinHostPort(p.Status.PodIP, gnmicAPIPort)})
			}
		}
		// shortcut: a deleted pod's collector check stays in the store until the monitor restarts, upgrade: drop the
		// components of collectors that left the list.
		last = cols
		return cols
	}
}
