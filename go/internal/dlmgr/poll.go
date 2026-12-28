package dlmgr

import "context"

// A receipt identifies a successfully persisted GET, not a reusable response.
// Callers still enumerate current jobs and run their own reconciliation paths.
type pollReceipt struct {
	target    pollTarget
	completed uint64
}

type pollTarget struct {
	job              *Job
	client           *serviceClient
	identity, remote string
	gen              uint64
}

// Keep one serialized poller, but allow a queued request to leave on cancel.
// Only overlapping requests can see receipts; no TTL or extra polling loop.
func (s *Service) beginPoll(ctx context.Context) (uint64, bool) {
	s.mu.Lock()
	s.pollers++
	since := s.pollSequence.Add(1)
	s.mu.Unlock()
	select {
	case s.pollMu <- struct{}{}:
		if ctx.Err() == nil {
			return since, true
		}
		<-s.pollMu
	case <-ctx.Done():
	}
	s.leavePoll()
	return 0, false
}

func (s *Service) leavePoll() {
	s.mu.Lock()
	s.pollers--
	if s.pollers == 0 {
		s.pollReads = nil
	}
	s.mu.Unlock()
}

func (s *Service) endPoll() {
	s.leavePoll()
	<-s.pollMu
}

// Caller holds mu on entry and return. Only ordinary active GETs come here;
// creating/retry/cancel and scrape reconciliation are never coalesced.
func (s *Service) pollActiveLocked(ctx context.Context, since uint64, id string, job *Job) bool {
	if !s.cfg.Enabled || !s.cfg.connected() {
		return false
	}
	r := pollTarget{
		job: job, client: s.client, identity: s.currentServiceIdentityLocked(),
		remote: remoteJobID(job), gen: s.currentJobGenLocked(id),
	}
	if old, ok := s.pollReads[id]; ok && old.completed > since && old.target == r && job.PollError == "" {
		return true
	}
	delete(s.pollReads, id)
	s.mu.Unlock()
	svc, err := r.client.getJob(ctx, r.remote)
	completed := s.pollSequence.Add(1)
	s.mu.Lock()
	if s.jobs[id] != job || s.currentJobGenLocked(id) != r.gen || s.currentServiceIdentityLocked() != r.identity || s.inflightOpLocked(id) != "" {
		return false
	}
	if err != nil {
		job.PollError = asServiceError(err).Message
		job.UpdatedAt = nowUnix(s.deps.Now)
		s.saveJobsLocked()
		return false
	}
	s.applyServiceJobLocked(job, svc)
	job.PollError = ""
	// Preserve existing in-memory and reconciliation behavior on save failure,
	// but never let that result satisfy a queued reader.
	if err := s.saveJobsErrLocked(); err == nil && s.pollers > 1 && ctx.Err() == nil && s.client == r.client {
		if s.pollReads == nil {
			s.pollReads = make(map[string]pollReceipt)
		}
		s.pollReads[id] = pollReceipt{target: r, completed: completed}
	}
	return true
}
