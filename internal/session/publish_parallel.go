package session

import (
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// The unit channel: every live unit's committed view, order-queue view and
// radar contact, built on joined worker goroutines while the calling
// goroutine builds the rest of the frame (INVARIANTS I1 "Parallel simulation
// exception", DESIGN_RUNTIME_DETERMINISM §2.5 "Parallel publication").
//
// The output is the serial builder's, byte for byte, whatever the workers'
// scheduling:
//
//   - Everything order-dependent is decided on the calling goroutine before
//     any executor builds the chunk it concerns: the live-unit list in
//     pool-slot order (I1), each unit's presentation identity in that order,
//     which units publish an order queue, and so the index of every unit's
//     view, contact and queue view. The workers start first and follow the
//     plan chunk by chunk, each chunk released with an atomic store after its
//     entries are written (startUnitChannel).
//   - The list is cut into fixed-size chunks, a function of the unit count
//     alone. A chunk writes only its own units' elements, at their final
//     indices, so the chunks are disjoint whichever goroutine claims one; the
//     calling goroutine claims the chunks no worker has reached once its own
//     part of the frame is built.
//   - Workers read only committed state that nothing writes until the frame is
//     committed: the tick is over, and the calling goroutine's overlapped work
//     writes the frame's other channels and its own caches, never a unit, a
//     queue, a route or a service a worker reads. The fog rebuild — the one
//     publication step that writes a word a worker's visibility sample reads —
//     runs before the channel starts (publishFrame), as does a playback's
//     presentation sensor pass, whose bank the workers read and which swaps
//     the visibility service's sensor diagnostics while it runs
//     (replay_view.go).
//   - The frame is committed only after every worker has joined.
//
// A session with too few units for the fork to pay builds the channel inline,
// through the same chunk loop, on the calling goroutine.

const (
	// publishChunkUnits is how many units one claim of the channel builds.
	publishChunkUnits = 32
	// publishWorkers is the most worker goroutines one publication starts;
	// the calling goroutine works beside them. Fixed, so the split never
	// depends on the host (I1); the published frame is the same for any
	// count. On the 5,000-unit benchmark (about 4,400 live units) eight
	// shortened the publication from about 1.4 ms to 0.9 ms against four;
	// six landed between, and twelve were slower than eight, the last of
	// them starting hundreds of microseconds late.
	publishWorkers = 8
	// publishParallelMinUnits is the live-unit count below which the channel
	// is built inline: starting and joining workers costs more than they save.
	publishParallelMinUnits = 4 * publishChunkUnits
	// publishChunkStripViews is the least number of strip views one claim of
	// the strip channel writes, the last claim of a strip excepted.
	publishChunkStripViews = 2048
)

// unitChannel is one publication's unit channel and the storage it reuses
// from tick to tick. It belongs to the calling goroutine between
// publications; during one, workers read its inputs and write the elements of
// the chunks they claim.
type unitChannel struct {
	live    []*units.Unit // live units, pool slot ascending (I1)
	ids     []uint64      // presentation identity per live unit
	queued  []bool        // whether the unit's order queue is published
	queueAt []int32       // per chunk, the index of its first queue view

	views    []frame.UnitView
	queues   []frame.OrderQueueView
	contacts []frame.RadarContactView

	viewer uint8
	reveal bool
	// bank says this publication's status words come from the perspective's
	// presentation sensor bank, for a viewer other than the viewing owner
	// (replay_view.go), rather than from the simulation's own.
	bank   bool
	chunks int
	next   atomic.Int64 // the next unclaimed chunk
	// planned is how many chunks, from the first, the calling goroutine has
	// planned: their identities, queue flags and first queue indices are
	// written. An executor builds a chunk only once it is planned.
	planned atomic.Int64
	// stopped tells an executor waiting on the plan that the publication was
	// abandoned.
	stopped    atomic.Bool
	queueCount int // the published order queues, once planned

	// scratch is one staging record per executor: [0] for the calling
	// goroutine, [w+1] for worker w.
	scratch []unitPublishScratch
	wg      sync.WaitGroup
	// failure carries a worker's panic to the calling goroutine, which
	// raises it after the join exactly as the inline build would have.
	failure atomic.Pointer[workerPanic]
	pending bool

	// perspective is the storage a playback draws another viewer from
	// (replay_view.go). It lives with the channel, whose workers read its
	// sensor bank, and outlasts each publication.
	perspective perspectiveView
}

type workerPanic struct{ value any }

// startUnitChannel decides every order-dependent part of the unit channel on
// the calling goroutine and starts the workers. finishUnitChannel must follow
// before anything reads the frame's unit, order-queue or radar channels. bank
// selects the perspective's presentation sensor bank, which must be complete
// before this is called.
func (s *Session) startUnitChannel(published *frame.Frame, viewer uint8, reveal, bank bool) *unitChannel {
	c := &s.unitChannel
	publication := s.ensurePublicationState()
	// The Community reload table is built on first use; build it here so no
	// worker writes it (community_hud.go).
	s.communityReloadNames()
	c.live = s.Units.AppendLive(c.live[:0]) // pool slot ascending (I1)
	n := len(c.live)
	c.viewer, c.reveal, c.bank = viewer, reveal, bank
	c.ids = resizeKeep(c.ids, n)
	c.queued = resizeKeep(c.queued, n)
	c.chunks = (n + publishChunkUnits - 1) / publishChunkUnits
	c.queueAt = resizeKeep(c.queueAt, c.chunks)
	// Grow each channel in place: the views and contacts to their final
	// length, the queues to their bound, one per unit, until the plan below
	// has counted them. The bodies Frame.Reset retained beneath the truncated
	// length are kept, so every element's nested piece, cargo, order and ring
	// storage is reused.
	c.views = extendKeep(published.Units, n)
	c.queues = extendKeep(published.OrderQueues, n)
	c.contacts = extendKeep(published.Radar.Contacts, n)
	workers := 0
	if n >= publishParallelMinUnits && s.publishWorkerLimit >= 0 {
		workers = min(publishWorkers, c.chunks-1)
		if s.publishWorkerLimit > 0 {
			workers = min(workers, s.publishWorkerLimit)
		}
	}
	if len(c.scratch) < workers+1 {
		c.scratch = append(c.scratch, make([]unitPublishScratch, workers+1-len(c.scratch))...)
	}
	c.next.Store(0)
	c.planned.Store(0)
	c.stopped.Store(false)
	c.failure.Store(nil)
	c.pending = true
	// The workers start before the plan, which they follow chunk by chunk: a
	// worker's first instructions run tens to hundreds of microseconds after
	// its start, time the calling goroutine spends planning. Until the plan
	// completes, a panic here stops them and joins them before it unwinds.
	if workers > 0 {
		c.wg.Add(workers)
		for w := 0; w < workers; w++ {
			go s.unitChannelWorker(c, &c.scratch[w+1])
		}
	}
	planned := false
	defer func() {
		if !planned {
			s.abandonUnitChannel(c)
		}
	}()
	queues := int32(0)
	for k := 0; k < c.chunks; k++ {
		c.queueAt[k] = queues
		lo := k * publishChunkUnits
		hi := min(lo+publishChunkUnits, n)
		for i := lo; i < hi; i++ {
			u := c.live[i]
			// Identities are allocated in slot order from one counter [I6].
			c.ids[i] = publication.unitIdentity(u)
			c.queued[i] = unitQueuePublished(u)
			if c.queued[i] {
				queues++
			}
		}
		// Chunk k's identities, queue flags and first queue index are
		// written; release it to the executors.
		c.planned.Store(int64(k + 1))
	}
	c.queueCount = int(queues)
	planned = true
	return c
}

// unitChannelWorker claims and builds chunks until none is left.
func (s *Session) unitChannelWorker(c *unitChannel, scratch *unitPublishScratch) {
	defer c.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			c.failure.CompareAndSwap(nil, &workerPanic{value: r})
			// Stop the other executors claiming further chunks; the frame
			// is abandoned with the panic.
			c.next.Store(int64(c.chunks))
			c.stopped.Store(true)
			s.stripChannel.stop()
		}
	}()
	s.buildUnitChunks(c, scratch)
	// The strip channel's chunks follow the unit channel's: by now it is
	// planned, and the calling goroutine claims beside the workers.
	s.buildStripChunks()
}

// buildUnitChunks builds every chunk the caller can claim.
func (s *Session) buildUnitChunks(c *unitChannel, scratch *unitPublishScratch) {
	for {
		k := int(c.next.Add(1) - 1)
		if k >= c.chunks {
			return
		}
		lo := k * publishChunkUnits
		hi := min(lo+publishChunkUnits, len(c.live))
		for c.planned.Load() <= int64(k) {
			if c.stopped.Load() {
				return
			}
			runtime.Gosched()
		}
		q := int(c.queueAt[k])
		for i := lo; i < hi; i++ {
			u := c.live[i]
			// The sensor status word is a pure read of the latched sensor
			// pass, read once for the view and the contact.
			status := s.publishedSensorStatus(c, u)
			if queue, ok := s.fillUnitView(&c.views[i], u, c.ids[i], c.queued[i], c.viewer, c.reveal, status, scratch); ok {
				setOrderQueueView(c.queues, q, queue, s.Catalog)
				q++
			}
			s.fillUnitContact(&c.contacts[i], u, c.viewer, c.reveal, status)
		}
	}
}

// publishedSensorStatus is the status word the channel publishes for u: the
// perspective's presentation bank when the channel reads it, otherwise the
// simulation's own word for the viewer.
func (s *Session) publishedSensorStatus(c *unitChannel, u *units.Unit) uint32 {
	if c.bank {
		return c.perspective.sensorStatus(c.viewer, u)
	}
	return s.sensorStatus(c.viewer, u)
}

// finishUnitChannel builds the chunks no worker has claimed, joins the
// workers and installs the channel on the frame. Contacts holds the unit
// contacts only; the projectile contacts follow them.
func (s *Session) finishUnitChannel(published *frame.Frame, c *unitChannel) {
	if c == nil || !c.pending {
		return
	}
	c.pending = false
	s.buildUnitChunks(c, &c.scratch[0])
	s.buildStripChunks()
	c.wg.Wait()
	if p := c.failure.Load(); p != nil {
		panic(p.value)
	}
	published.Units = c.views
	published.OrderQueues = c.queues[:c.queueCount]
	published.Radar.Contacts = c.contacts
}

// abandonUnitChannel joins a channel that was started but never finished:
// it stops further claims and waits for the workers, so none outlives the
// publication that started it.
func (s *Session) abandonUnitChannel(c *unitChannel) {
	if c == nil || !c.pending {
		return
	}
	c.pending = false
	c.next.Store(int64(c.chunks))
	c.stopped.Store(true)
	s.stripChannel.stop()
	c.wg.Wait()
}

// The strip channel: one view per live strip sub-record, in the composer's
// walk order (strips.go appendStripViews), written in chunks by the unit
// channel's workers and the calling goroutine (DESIGN_RUNTIME_DETERMINISM
// §2.5 "Parallel publication").
//
// The output is the serial builder's, byte for byte. The calling goroutine
// plans it before any worker starts: it walks the table once, in order, and
// cuts each strip's containers into runs, recording where each run's first
// view goes. A run writes only its own views, at their final indices, through
// the same body the serial builder runs. Nothing writes a strip object between
// the phase-11 sweep and the commit, so a worker reads only committed state.
type stripChannel struct {
	chunks []stripChunk
	views  []frame.StripView
	tick   uint32
	next   atomic.Int64 // the next unclaimed chunk
}

// stripChunk is one claim: containers [lo, hi) of one strip, whose first view
// is views[base].
type stripChunk struct {
	strip  int32
	lo, hi int32
	base   int32
}

// stop ends further claims; chunks already claimed finish.
func (c *stripChannel) stop() { c.next.Store(int64(len(c.chunks))) }

// planStripChannel decides every chunk of the strip channel on the calling
// goroutine. out is the frame slot's retained strip storage. It must run
// before the unit channel starts, whose workers claim these chunks, and
// finishStripChannel must follow before anything reads the frame's strips.
func (s *Session) planStripChannel(tick uint32, out []frame.StripView) {
	c := &s.stripChannel
	c.chunks, c.tick = c.chunks[:0], tick
	total := 0
	if s.strips != nil {
		for strip := 0; strip < stripCount; strip++ {
			objs := s.strips.strips[strip]
			lo, base := 0, total
			for i := range objs {
				if !objs[i].mirrored() {
					continue
				}
				total += len(objs[i].particles)
				if total-base >= publishChunkStripViews {
					c.chunks = append(c.chunks, stripChunk{strip: int32(strip), lo: int32(lo), hi: int32(i + 1), base: int32(base)})
					lo, base = i+1, total
				}
			}
			if total > base {
				c.chunks = append(c.chunks, stripChunk{strip: int32(strip), lo: int32(lo), hi: int32(len(objs)), base: int32(base)})
			}
		}
	}
	c.views = slices.Grow(out[:0], total)[:total]
	c.next.Store(0)
}

// buildStripChunks builds every strip chunk the caller can claim.
func (s *Session) buildStripChunks() {
	c := &s.stripChannel
	for {
		k := int(c.next.Add(1) - 1)
		if k >= len(c.chunks) {
			return
		}
		ch := c.chunks[k]
		writeStripViews(s.strips.strips[ch.strip][ch.lo:ch.hi], int(ch.strip), c.tick, c.views[ch.base:])
	}
}

// finishStripChannel installs the channel on the frame. While a unit channel
// is pending, the calling goroutine leaves the unclaimed chunks to its join
// (finishUnitChannel), which builds them after the unit chunks and waits for
// the workers before the commit. The calling goroutine reaches this point
// long before the workers finish their unit chunks; building the strips here
// put most of their views on it while its own serial part of the frame
// waited and the workers, done with their units, sat idle. Without a unit
// channel it builds them here. Nothing reads the frame's strips before the
// commit.
func (s *Session) finishStripChannel(published *frame.Frame) {
	if !s.unitChannel.pending {
		s.buildStripChunks()
	}
	published.Strips = s.stripChannel.views
}

// resizeKeep returns s with length n, reusing its storage when it is large
// enough. Every element below n is overwritten by the caller.
func resizeKeep[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

// extendKeep returns s with length n, keeping every element body s's storage
// already holds below n, nested storage included, and zero elements past its
// capacity. The caller writes every element below n that it publishes.
func extendKeep[T any](s []T, n int) []T {
	if n <= cap(s) {
		return s[:n]
	}
	return append(s[:cap(s)], make([]T, n-cap(s))...)
}

// setOrderQueueView writes one unit's queue view at its final index, keeping
// the order storage that element held.
func setOrderQueueView(dst []frame.OrderQueueView, i int, src orders.SnapshotQueue, cat *content.Catalog) {
	primary, secondary := dst[i].Primary, dst[i].Secondary
	dst[i] = frame.OrderQueueView{
		Unit: src.Unit, PrimaryTruncated: src.PrimaryTruncated, SecondaryTruncated: src.SecondaryTruncated,
		Primary:   snapshotOrderViewsInto(primary, src.Primary, cat),
		Secondary: snapshotOrderViewsInto(secondary, src.Secondary, cat),
	}
}
