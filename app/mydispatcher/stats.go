package mydispatcher

import (
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/features/stats"
)

// Xray 26.3.27 does the lookup and registration in separate critical sections.
// If another connection won the race, both Dispatch and WrapLink must attach
// the winning counter. The normal lookup path stays lock-free on our side.
type linkStats struct{ stats.Manager }

func (s linkStats) RegisterCounter(name string) (stats.Counter, error) {
	c, err := s.Manager.RegisterCounter(name)
	if err != nil {
		if existing := s.Manager.GetCounter(name); existing != nil {
			return existing, nil
		}
	}
	return c, err
}

type SizeStatWriter struct {
	Counter stats.Counter
	Writer  buf.Writer
}

func (w *SizeStatWriter) WriteMultiBuffer(mb buf.MultiBuffer) error {
	w.Counter.Add(int64(mb.Len()))
	return w.Writer.WriteMultiBuffer(mb)
}

func (w *SizeStatWriter) Close() error {
	return common.Close(w.Writer)
}

func (w *SizeStatWriter) Interrupt() {
	common.Interrupt(w.Writer)
}
