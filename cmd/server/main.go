// Command reefer-scheduler runs the cold-chain reefer slot scheduler.
package main

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"syscall"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/config"
	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/service"
	"github.com/coldchain/reefer-scheduler/internal/store"
	"github.com/coldchain/reefer-scheduler/internal/transport"
)

func main() {
	cfg := config.Load()

	repo := store.New(cfg.SnapshotPath)
	if err := repo.LoadSnapshot(); err != nil {
		log.Printf("snapshot load: %v", err)
	}
	if emptyStore(repo) {
		seedDefaultCabins(repo)
	}

	clock := service.SystemClock{}
	booking := service.NewBookingService(repo, service.ConfigView{DefaultTolerance: cfg.DefaultTolerance}, clock)
	monitor := service.NewMonitorService(repo, service.MonitorConfig{
		DefaultTolerance:    cfg.DefaultTolerance,
		SafetyTempThreshold: cfg.SafetyTempThreshold,
		CurveInterval:       time.Hour,
	}, clock)
	scheduler := service.NewSchedulerService(repo, booking, service.SchedulerConfig{
		CustomsDeadline:  cfg.CustomsDeadline,
		PortChangeWindow: cfg.PortChangeWindow,
		MonitorInterval:  cfg.MonitorInterval,
	}, clock)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	go scheduler.Run(ctx)

	api := transport.NewAPI(booking, monitor, scheduler, repo)
	srv := transport.NewServer(cfg.HTTPAddr, api.Routes())

	log.Printf("reefer-scheduler listening on %s", cfg.HTTPAddr)
	go func() {
		if err := srv.Start(); err != nil {
			log.Printf("server stopped: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown: %v", err)
	}
}

func emptyStore(s *store.Store) bool {
	empty := true
	s.View(func(d *store.StoreData) {
		empty = len(d.Slots) == 0
	})
	return empty
}

// seedDefaultCabins provisions three reefer cabins so a fresh instance is
// immediately usable without external setup.
func seedDefaultCabins(s *store.Store) {
	cabins := []struct {
		id    string
		count int
	}{
		{"C1", 6},
		{"C2", 6},
		{"C3", 6},
	}
	for _, c := range cabins {
		s.Apply(func(d *store.StoreData) {
			for i := 1; i <= c.count; i++ {
				id := fmt.Sprintf("%s-S%d", c.id, i)
				if _, ok := d.Slots[id]; ok {
					continue
				}
				d.Slots[id] = domain.Slot{
					ID:       id,
					CabinID:  c.id,
					Seq:      i,
					Capacity: 1.0,
					Status:   domain.SlotStatusAvailable,
				}
			}
		})
	}
}
