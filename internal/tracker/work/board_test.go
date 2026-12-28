package work_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// slowDocs takes one second for each read of the project.
type slowDocs struct {
	*docs
	reads atomic.Int32
}

func (s *slowDocs) Snapshot(key string) (source.ProjectSnapshot, bool) {
	s.reads.Add(1)
	p, ok := s.docs.Snapshot(key)
	time.Sleep(time.Second)
	return p, ok
}

// The callers of one time share one read of the documents. A caller after a change of the project does not get the old
// read, and a change of another project starts no read.
func TestCallersShareARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		slow := &slowDocs{docs: &d.docs}
		o := d.board.Options()
		o.Docs = slow
		b := work.NewBoard(o)
		titles := make(chan string, 5)
		read := func() {
			i, err := b.Item("FAKE-2")
			if err != nil {
				t.Error(err)
			}
			titles <- i.Item.Title
		}
		for range 3 {
			go read()
		}
		synctest.Wait() // the three callers wait for the read
		p, _ := d.docs.Snapshot(d.docs.ref.StoreKey())
		var old string
		for n := range p.Items {
			if p.Items[n].Key == "FAKE-2" {
				old, p.Items[n].Title = p.Items[n].Title, "New title"
			}
		}
		must(t, d.docs.put(p))
		b.Changed("another project")
		go read()
		synctest.Wait()
		b.Changed(d.docs.ref.StoreKey())
		go read()
		got := map[string]int{}
		for range 5 {
			got[<-titles]++
		}
		if got[old] != 4 || got["New title"] != 1 || slow.reads.Load() != 2 {
			t.Errorf("titles %v after %d reads", got, slow.reads.Load())
		}
	})
}
