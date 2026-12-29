package runtime

import "context"

// ManagedFrontend is the lifecycle boundary consumed by the multi-frontend
// supervisor. Product behavior lives behind its input dispatcher.
type ManagedFrontend interface {
	Prepare(context.Context) error
	StartInboundGC()
	ResetStartupState() error
	RecoverFrontend() error
	Serve() error
	StartBackground()
	Stop(context.Context) error
}

// LifecycleResource is a process-shared resource started before frontends and
// stopped in reverse order after all frontends stop.
type LifecycleResource interface {
	Start(context.Context) error
	Stop(context.Context) error
}

type FrontendGroup struct {
	SharedResources []LifecycleResource
	Frontends       []ManagedFrontend
}

func (g FrontendGroup) Start(ctx context.Context) error {
	startedResources := make([]LifecycleResource, 0, len(g.SharedResources))
	for _, res := range g.SharedResources {
		if res == nil {
			continue
		}
		if err := res.Start(ctx); err != nil {
			_ = stopResources(ctx, startedResources)
			return err
		}
		startedResources = append(startedResources, res)
	}
	started := make([]ManagedFrontend, 0, len(g.Frontends))
	for _, frontend := range g.Frontends {
		// Prepare may have admitted work before failing. Include it in rollback.
		started = append(started, frontend)
		if err := frontend.Prepare(ctx); err != nil {
			_ = stopFrontends(ctx, started)
			_ = stopResources(ctx, startedResources)
			return err
		}
	}
	for _, frontend := range g.Frontends {
		frontend.StartInboundGC()
	}
	for _, frontend := range g.Frontends {
		if err := frontend.ResetStartupState(); err != nil {
			_ = stopFrontends(ctx, started)
			_ = stopResources(ctx, startedResources)
			return err
		}
	}
	for _, frontend := range g.Frontends {
		if err := frontend.RecoverFrontend(); err != nil {
			_ = stopFrontends(ctx, started)
			_ = stopResources(ctx, startedResources)
			return err
		}
	}
	for _, frontend := range g.Frontends {
		if err := frontend.Serve(); err != nil {
			_ = stopFrontends(ctx, started)
			_ = stopResources(ctx, startedResources)
			return err
		}
	}
	for _, frontend := range g.Frontends {
		frontend.StartBackground()
	}
	return nil
}
func (g FrontendGroup) Stop(ctx context.Context) error {
	first := stopFrontends(ctx, g.Frontends)
	if err := stopResources(ctx, g.SharedResources); err != nil && first == nil {
		first = err
	}
	return first
}
func stopResources(ctx context.Context, resources []LifecycleResource) error {
	var first error
	for i := len(resources) - 1; i >= 0; i-- {
		if resources[i] == nil {
			continue
		}
		if err := resources[i].Stop(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}
func stopFrontends(ctx context.Context, frontends []ManagedFrontend) error {
	var first error
	for i := len(frontends) - 1; i >= 0; i-- {
		if err := frontends[i].Stop(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}
