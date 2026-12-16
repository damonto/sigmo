package modemtask

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/modem"
)

// Registry is the part of modem.Registry needed to follow modem presence.
type Registry interface {
	Modems(context.Context) (map[string]*modem.Modem, error)
	Subscribe(context.Context, func(modem.ModemEvent) error) (func(), error)
}

// Both indexes point to the same worker. Retain the generation after stopping
// so a startup snapshot or delayed event cannot resurrect a retired worker.
type worker struct {
	generation uint64
	cancel     context.CancelFunc
}

func (w *worker) stop() {
	if w != nil && w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
}

type presence struct {
	start       func(context.Context, *modem.Modem)
	mu          sync.Mutex
	wg          sync.WaitGroup
	stopping    bool
	byPath      map[string]*worker
	byEquipment map[string]*worker // Optional for workers that follow a modem across paths.
}

// Run starts one worker per present path and waits for all workers on shutdown.
func Run(ctx context.Context, registry Registry, start func(context.Context, *modem.Modem)) error {
	return (&presence{start: start}).run(ctx, registry)
}

// RunByEquipment follows the latest generation of each equipment identifier.
// Devices without an identifier are tracked by path.
func RunByEquipment(ctx context.Context, registry Registry, start func(context.Context, *modem.Modem)) error {
	return (&presence{start: start, byEquipment: make(map[string]*worker)}).run(ctx, registry)
}

func (p *presence) run(ctx context.Context, registry Registry) error {
	if registry == nil {
		return errors.New("modem registry is required")
	}
	if p.start == nil {
		return errors.New("modem start function is required")
	}
	p.byPath = make(map[string]*worker)
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		p.mu.Lock()
		p.stopping = true
		p.mu.Unlock()
		cancel()
		p.wg.Wait()
	}()
	unsubscribe, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		switch event.Type {
		case modem.ModemEventAdded, modem.ModemEventChanged:
			if event.Modem == nil {
				return nil
			}
			path := cmp.Or(event.Path, event.Modem.Path())
			p.add(ctx, event.Modem, path, event.Generation)
			previous := cmp.Or(event.PreviousPath, event.Previous.Path())
			if event.Previous != nil && previous != "" && previous != path {
				p.remove(previous, event.Previous.Generation(), event.Previous)
			}
		case modem.ModemEventRemoved:
			p.remove(event.Path, event.Generation, event.Modem)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("subscribe modem presence: %w", err)
	}
	defer unsubscribe()
	present, err := registry.Modems(ctx)
	if err != nil {
		return fmt.Errorf("list present modems: %w", err)
	}
	for path, m := range present {
		p.add(ctx, m, cmp.Or(path, m.Path()), m.Generation())
	}
	<-ctx.Done()
	return nil
}

func (p *presence) remove(path string, generation uint64, m *modem.Modem) {
	path = cmp.Or(path, m.Path())
	generation = cmp.Or(generation, m.Generation())
	p.mu.Lock()
	defer p.mu.Unlock()
	if m == nil && generation == 0 && p.byPath[path] != nil {
		generation = p.byPath[path].generation
	}
	retire(p.byPath, path, generation)
	if p.byEquipment != nil && m != nil && m.EquipmentIdentifier != "" {
		retire(p.byEquipment, m.EquipmentIdentifier, generation)
	}
}

// A removal can overtake the corresponding add on either index.
func retire(index map[string]*worker, key string, generation uint64) {
	current := index[key]
	if current != nil && current.generation > generation {
		return
	}
	current.stop()
	index[key] = &worker{generation: generation}
}

func (p *presence) add(ctx context.Context, m *modem.Modem, path string, generation uint64) {
	if m == nil || ctx.Err() != nil {
		return
	}
	generation = cmp.Or(generation, m.Generation())
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopping {
		return
	}
	select {
	case <-m.Done():
		return
	default:
	}
	id := m.EquipmentIdentifier
	previous, equipment := p.byPath[path], p.byEquipment[id]
	if previous != nil && previous.generation >= generation {
		return
	}
	if equipment != nil && equipment.generation >= generation {
		return
	}
	previous.stop()
	equipment.stop()
	workerCtx, cancel := context.WithCancel(ctx)
	w := &worker{generation: generation, cancel: cancel}
	p.byPath[path] = w
	if p.byEquipment != nil && id != "" {
		p.byEquipment[id] = w
	}
	p.wg.Go(func() {
		select {
		case <-m.Done():
			cancel()
		case <-workerCtx.Done():
		}
	})
	p.wg.Go(func() {
		defer p.finish(w)
		if workerCtx.Err() == nil {
			p.start(workerCtx, m)
		}
	})
}

func (p *presence) finish(w *worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.stop()
}
