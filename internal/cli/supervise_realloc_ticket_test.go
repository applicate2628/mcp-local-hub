package cli

import (
	"reflect"
	"slices"
	"testing"

	"mcp-local-hub/internal/api"
)

func newLSPReallocTicketTestFixture(t *testing.T) (*supervisorController, api.SupervisorDaemon, string, uint64) {
	t.Helper()
	c := &supervisorController{
		intentCache:   newIntentCache(),
		tracker:       NewDaemonRuntimeTracker(),
		daemonIntent:  newDaemonIntentCache(),
		eventLoop:     api.NewEventLoop(8),
		failureWindow: respawnFailureWindow,
		ctx:           t.Context(),
	}
	d := lspWorkspaceProxyDescriptor()
	d.LSPRegistrationID = "one"
	task := canonicalSupervisorTaskName(d.TaskName)
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
	c.smStates.Store(task, api.StBackoffWaiting)
	return c, d, task, c.nextRespawnArmGen(task)
}

func mustLSPReallocTestTicket(t *testing.T, c *supervisorController, d api.SupervisorDaemon) *reallocTicket {
	t.Helper()
	ticket := c.newReallocTicket(d)
	if ticket == nil {
		t.Fatal("newReallocTicket returned nil for an armed LSP descriptor")
	}
	return ticket
}

func TestLSPReallocTicketCapturesOriginAndEpoch(t *testing.T) {
	c, d, task, epoch := newLSPReallocTicketTestFixture(t)
	d.Args = slices.Clone(d.Args)
	if len(d.Args) == 0 {
		t.Fatal("fixture must have an argument to test slice ownership")
	}
	want := d
	want.TaskName = task
	want.Args = slices.Clone(d.Args)

	ticket := mustLSPReallocTestTicket(t, c, d)
	d.Args[0] += "-changed"
	c.nextRespawnArmGen(task)

	if ticket.epoch != epoch {
		t.Errorf("ticket epoch = %d, want original epoch %d", ticket.epoch, epoch)
	}
	if !reflect.DeepEqual(ticket.origin, want) {
		t.Error("ticket did not preserve the original canonical descriptor")
	}
}

func TestLSPReallocTicketRequiresInFlightIdentity(t *testing.T) {
	c, d, task, _ := newLSPReallocTicketTestFixture(t)
	first := mustLSPReallocTestTicket(t, c, d)
	second := mustLSPReallocTestTicket(t, c, d)

	if !first.current(c, 0, false) || first.current(c, 0, true) {
		t.Fatal("an empty in-flight slot should only reject checks that require ownership")
	}
	c.reallocInFlight.Store(task, first)
	if !first.current(c, 0, true) || second.current(c, 0, true) {
		t.Fatal("only the exact in-flight ticket should pass")
	}
	c.reallocInFlight.Store(task, second)
	if first.current(c, 0, true) || !second.current(c, 0, true) {
		t.Fatal("replacing the in-flight ticket should transfer ownership")
	}
}

func TestLSPReallocTicketRejectsStaleOrigin(t *testing.T) {
	for _, name := range []string{"registration", "command", "epoch", "idle", "missing"} {
		t.Run(name, func(t *testing.T) {
			c, d, task, _ := newLSPReallocTicketTestFixture(t)
			ticket := mustLSPReallocTestTicket(t, c, d)
			if !ticket.current(c, 0, false) {
				t.Fatal("fresh ticket is not current")
			}

			switch name {
			case "registration":
				d.LSPRegistrationID = "two"
				c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
			case "command":
				d.Command += "-changed"
				c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
			case "epoch":
				c.nextRespawnArmGen(task)
			case "idle":
				c.smStates.Store(task, api.StIdle)
			case "missing":
				c.intentCache.Refresh(&api.SupervisorIntentFile{})
			}

			if ticket.current(c, 0, false) {
				t.Fatalf("ticket remained current after %s changed", name)
			}
		})
	}
}

func TestLSPReallocTicketAcceptsOnlyExactRefreshedPort(t *testing.T) {
	const newPort = 9460
	c, d, task, _ := newLSPReallocTicketTestFixture(t)
	ticket := mustLSPReallocTestTicket(t, c, d)
	c.reallocInFlight.Store(task, ticket)

	d.Args = slices.Clone(d.Args)
	moved, ok := api.MovedLSPReallocationDescriptor(d, newPort)
	if !ok || api.SameLSPReallocationDescriptor(d, moved) {
		t.Fatal("fixture did not produce a distinct replacement descriptor")
	}
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{moved}})

	for _, port := range []int{0, newPort + 1, newPort} {
		if got, want := ticket.current(c, port, true), port == newPort; got != want {
			t.Errorf("current with port %d = %t, want %t", port, got, want)
		}
	}

	moved.LSPRegistrationID = "two"
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{moved}})
	c.nextRespawnArmGen(task)
	owner := mustLSPReallocTestTicket(t, c, moved)
	c.reallocInFlight.Store(task, owner)
	if !owner.current(c, newPort, true) || ticket.current(c, newPort, false) {
		t.Fatal("the subsequent owner should be current without reviving the stale ticket")
	}
}

func TestLSPReallocTicketConsumeRefreshRejectsStaleDelivery(t *testing.T) {
	for _, name := range []string{"older intent generation", "replaced pending ticket"} {
		t.Run(name, func(t *testing.T) {
			c, d, task, _ := newLSPReallocTicketTestFixture(t)
			cached := api.SupervisorDaemon{TaskName: "realloc-cached-probe", Command: d.Command}
			incoming := api.SupervisorDaemon{TaskName: "realloc-incoming-probe", Command: d.Command}
			cachedTask := canonicalSupervisorTaskName(cached.TaskName)
			incomingTask := canonicalSupervisorTaskName(incoming.TaskName)

			c.intentCache.Refresh(&api.SupervisorIntentFile{
				IntentGeneration: 2,
				Daemons:          []api.SupervisorDaemon{d, cached},
			})
			if _, ok := c.intentCache.LookupCanonical(cachedTask); !ok {
				t.Fatal("fixture did not install the cached snapshot")
			}
			ticket := mustLSPReallocTestTicket(t, c, d)
			if !ticket.current(c, 0, false) {
				t.Fatal("fixture ticket is not current")
			}
			c.reallocPending.Store(task, ticket)

			snapshot := &api.SupervisorIntentFile{
				IntentGeneration: 1,
				Daemons:          []api.SupervisorDaemon{d, incoming},
			}
			var replacement *reallocTicket
			if name == "replaced pending ticket" {
				// Keep the incoming generation newer so only pending ownership can veto it.
				snapshot.IntentGeneration = 3
				replacement = mustLSPReallocTestTicket(t, c, d)
				c.reallocPending.Store(task, replacement)
			}

			delivery := newReallocDelivery()
			envelope := lspRefreshEnvelope{ticket: ticket, intent: snapshot, consume: delivery.consume}
			c.consumeLSPRefresh(api.LoopEvent{
				Kind:     evLSPRefresh,
				TaskName: task,
				Body:     map[string]any{"refresh": envelope},
			})

			if _, ok := c.intentCache.LookupCanonical(cachedTask); !ok {
				t.Error("refresh displaced the cached snapshot")
			}
			if _, ok := c.intentCache.LookupCanonical(incomingTask); ok {
				t.Error("refresh installed the incoming snapshot")
			}
			if replacement != nil {
				if pending, ok := c.reallocPending.Load(task); !ok || pending != replacement {
					t.Error("stale delivery displaced the replacement pending ticket")
				}
			}
		})
	}
}

func TestConsumeLSPRefreshSameGenerationReread(t *testing.T) {
	const port = 9460
	for _, tc := range []struct {
		name                  string
		alreadyMoved, replace bool
		proven, want          bool
	}{
		{name: "target-only fallback", proven: true, want: true},
		{name: "watcher moved first", alreadyMoved: true, proven: true, want: true},
		{name: "replaced pointer", replace: true, proven: true},
		{name: "no durable proof"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d, task, _ := newLSPReallocTicketTestFixture(t)
			ticket := mustLSPReallocTestTicket(t, c, d)
			if tc.proven {
				ticket.committedPort.Store(port)
			}
			c.reallocPending.Store(task, ticket)
			c.reallocFailCount.Store(task, 2)

			moved, ok := api.MovedLSPReallocationDescriptor(ticket.origin, port)
			if !ok || api.SameLSPReallocationDescriptor(ticket.origin, moved) {
				t.Fatal("fixture needs a distinct valid port move")
			}
			sibling := api.SupervisorDaemon{TaskName: "realloc-sibling", Command: d.Command}
			changed := sibling
			changed.Command += "-changed"
			extra := api.SupervisorDaemon{TaskName: "realloc-disk-only", Command: d.Command}

			local := d
			if tc.alreadyMoved {
				local = moved
			}
			install := func() {
				c.intentCache.Refresh(&api.SupervisorIntentFile{
					IntentGeneration: 2,
					Daemons:          []api.SupervisorDaemon{local, sibling},
				})
			}
			install()
			observed := c.intentCache.CurrentIntent()
			if tc.replace {
				install()
			}
			before := c.intentCache.CurrentIntent()
			if tc.replace && before == observed {
				t.Fatal("fixture did not replace the cache pointer")
			}
			disk := &api.SupervisorIntentFile{
				IntentGeneration: 2,
				Daemons:          []api.SupervisorDaemon{moved, changed, extra},
			}
			deliver := func() bool {
				delivery := newReallocDelivery()
				c.consumeLSPRefresh(api.LoopEvent{
					Kind:     evLSPRefresh,
					TaskName: task,
					Body: map[string]any{"refresh": lspRefreshEnvelope{
						ticket: ticket, observed: observed, intent: disk, consume: delivery.consume,
					}},
				})
				return delivery.applied
			}

			for i := 0; i < 2; i++ {
				if got := deliver(); got != tc.want {
					t.Fatalf("delivery %d acknowledged = %t, want %t", i, got, tc.want)
				}
			}
			wantCount := 0
			wantDaemon := local
			if tc.want {
				wantCount, wantDaemon = 1, moved
			}
			if got := int(reallocCount(c, task)); got != wantCount {
				t.Errorf("reallocation count = %d, want %d", got, wantCount)
			}
			if _, remains := c.reallocFailCount.Load(task); remains == tc.want {
				t.Errorf("failure counter remains = %t, want %t", remains, !tc.want)
			}
			current := c.intentCache.CurrentIntent()
			got := current.FindSupervisorDaemonByTaskName(task)
			if got == nil || !api.SameLSPReallocationDescriptor(wantDaemon, *got) {
				t.Fatal("unexpected cached target")
			}
			if got := current.FindSupervisorDaemonByTaskName(sibling.TaskName); got == nil ||
				!reflect.DeepEqual(*got, sibling) {
				t.Fatal("recovery changed the cached sibling")
			}
			if current.FindSupervisorDaemonByTaskName(extra.TaskName) != nil {
				t.Fatal("recovery imported a disk-only sibling")
			}
			if (!tc.want || tc.alreadyMoved) && current != before {
				t.Fatal("delivery unnecessarily replaced the cache pointer")
			}
		})
	}
}
