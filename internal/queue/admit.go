package queue

import "time"

// admit pulls the prefix of the queue that can start now.
// It does not step past a job that is waiting for cores, for a command
// already running, or for pacman prep to finish.
// q.mu is held by the caller.
func (q *Queue) admit() []*Job {
	if q.prep > 0 {
		return nil
	}
	q.compactOrder()
	if len(q.order) == 0 {
		return nil
	}
	free := q.cpus - q.busy
	if free < 0 {
		free = 0
	}
	origFree := free
	other := q.nonPkgRunning()
	var chosen []*Job
	reserved := 0
	pkgCount := 0
	mode := ""
	burstHolding := q.holding

	for _, id := range q.order {
		job := q.jobs[id]
		if job == nil {
			continue
		}
		isPkg := packageKind(job.Kind)
		if mode == "" {
			if isPkg {
				mode = "pkg"
			} else {
				mode = "other"
			}
		} else if isPkg != (mode == "pkg") {
			break
		}
		if isPkg && (other || q.pkgRunning+pkgCount >= maxPkgCompiles) {
			break
		}
		if exclusive(job.Kind) && burstHolding {
			break
		}
		need := job.Jobs
		if job.Flex || need < 1 {
			need = 1
		}
		effectiveBusy := q.busy + reserved
		if effectiveBusy > 0 && free < need {
			break
		}
		use := need
		if job.Flex {
			use = 1
		}
		if use > free {
			use = free
		}
		if use < 1 {
			use = 1
		}
		chosen = append(chosen, job)
		if free >= use {
			free -= use
		} else {
			free = 0
		}
		reserved += use
		if isPkg {
			pkgCount++
		}
		if exclusive(job.Kind) {
			burstHolding = true
		}
		if free <= 0 {
			break
		}
	}
	if len(chosen) == 0 {
		return nil
	}
	q.assignShares(chosen, origFree)
	chosenIDs := map[string]bool{}
	for _, job := range chosen {
		chosenIDs[job.ID] = true
		if job.Jobs < 1 {
			job.Jobs = 1
		}
		job.Status = StatusRunning
		job.Started = time.Now()
		q.busy += job.Jobs
		if packageKind(job.Kind) {
			q.prep++
			q.pkgRunning++
			job.prepHeld = true
		}
		if exclusive(job.Kind) {
			q.holding = true
		}
	}
	var rest []string
	for _, id := range q.order {
		if chosenIDs[id] || q.jobs[id] == nil {
			continue
		}
		rest = append(rest, id)
	}
	q.order = rest
	return chosen
}

// assignShares gives serial flex packages one core and splits what remains
// across the parallel flex packages admitted with them. Jobs that already
// named a thread count keep it.
func (q *Queue) assignShares(jobs []*Job, free int) {
	if free < 1 {
		free = 1
	}
	var serials, parallels []*Job
	fixed := 0
	for _, job := range jobs {
		if !job.Flex {
			if job.Jobs < 1 {
				job.Jobs = 1
			}
			fixed += job.Jobs
			continue
		}
		if job.Parallel {
			parallels = append(parallels, job)
			continue
		}
		serials = append(serials, job)
	}
	for _, job := range serials {
		job.Jobs = 1
	}
	if len(parallels) == 0 {
		return
	}
	remain := free - fixed - len(serials)
	if remain < len(parallels) {
		remain = len(parallels)
	}
	base := remain / len(parallels)
	extra := remain % len(parallels)
	for i, job := range parallels {
		job.Jobs = base
		if i < extra {
			job.Jobs++
		}
		if job.Jobs < 1 {
			job.Jobs = 1
		}
		if job.Jobs > q.cpus {
			job.Jobs = q.cpus
		}
	}
}

func (q *Queue) compactOrder() {
	var out []string
	for _, id := range q.order {
		if q.jobs[id] != nil {
			out = append(out, id)
		}
	}
	q.order = out
}

func (q *Queue) nonPkgRunning() bool {
	for _, job := range q.jobs {
		if job.Status == StatusRunning && !packageKind(job.Kind) {
			return true
		}
	}
	return false
}

// releasePrep opens the scheduler once a package job has finished clone and pacman prep.
// A second call is a no-op. finishJob also clears a prep hold the runner never dropped.
func (q *Queue) releasePrep(job *Job) {
	q.mu.Lock()
	released := false
	if job.prepHeld {
		job.prepHeld = false
		if q.prep > 0 {
			q.prep--
		}
		released = true
	}
	q.mu.Unlock()
	if released {
		q.wake()
	}
}

// ensureRepos runs pacman -Syu for the first package build of a quiet period.
// Callers hold deps.WithPacman, so two builds cannot both decide they are first.
func (q *Queue) ensureRepos(logf func(string)) error {
	q.mu.Lock()
	need := !q.repoSynced
	if need {
		q.repoSynced = true
	}
	q.mu.Unlock()
	if !need {
		return nil
	}
	if err := syncRepos(logf); err != nil {
		q.mu.Lock()
		q.repoSynced = false
		q.mu.Unlock()
		return err
	}
	return nil
}
