package exporter

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	mock_models "github.com/LazarenkoA/prometheus_1C_exporter/explorers/mock"
	"github.com/LazarenkoA/prometheus_1C_exporter/settings"
	"github.com/golang/mock/gomock"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSessionsDataForTest собирает экспортер в обход Construct:
// Construct запускает фоновые горутины fillBaseList и collectingMetrics(5*time.Second),
// которые мешают детерминированной проверке самого collectingMetrics.
func newSessionsDataForTest() *ExporterSessionsData {
	exp := new(ExporterSessionsData)
	exp.BaseExporter = newBase("sessions_data_test")
	exp.settings = &settings.Settings{}
	exp.buff = map[string]*sessionsData{}
	// TTL кеша меньше задержки опроса, поэтому каждый цикл ходит в мок runner
	exp.cache = expirable.NewLRU[string, []map[string]string](5, nil, time.Millisecond)

	return exp
}

// sessionRACData формирует вывод "rac session list" для одного сеанса с заданными значениями.
func sessionRACData(sessionID, memoryCurrent, readTotal, writeCurrent string) string {
	return fmt.Sprintf(`session                          : f028ea3e-5402-4f15-8194-34cb70bca0c4
session-id                       : %s
infobase                         : 899bbbb8-7ffb-4e91-9b3b-8638793108ec
user-name                        : 9002013361_167
host                             : srv-1c
app-id                           : 1CV8C
memory-current                   : %s
memory-total                     : 268360299
read-current                     : 0
read-total                       : %s
write-current                    : %s
write-total                      : 175335554
duration-all                     : 100430
duration-all-dbms                : 24372
duration-current                 : 12
duration-current-dbms            : 130
cpu-time-current                 : 3
cpu-time-total                   : 59852
dbms-bytes-all                   : 272061205
calls-all                        : 1221
`, sessionID, memoryCurrent, readTotal, writeCurrent)
}

// runCollecting запускает collectingMetrics в горутине и возвращает канал,
// который закрывается при её завершении.
func runCollecting(exp *ExporterSessionsData, delay time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		exp.collectingMetrics(delay)
	}()
	return done
}

func waitCollectingDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("collectingMetrics не завершился в течение секунды")
	}
}

func TestExporterSessionsData_collectingMetrics(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()

	run := mock_models.NewMockIRunner(c)

	t.Run("новый сеанс попадает в буфер", func(t *testing.T) {
		exp := newSessionsDataForTest()
		defer exp.cancel()
		exp.runner = run
		exp.clusterID = "123" // GetClusterID не должен ходить в rac

		run.EXPECT().Run(gomock.Any()).DoAndReturn(func(_ *exec.Cmd) (string, error) {
			exp.cancel() // завершаем цикл после первой же итерации
			return sessionRACData("590", "10", "112815764", "4"), nil
		})

		done := runCollecting(exp, time.Millisecond*25)
		waitCollectingDone(t, done)

		exp.mx.RLock()
		v, ok := exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"]
		require.True(t, ok, "сеанс должен попасть в буфер")
		got := *v
		exp.mx.RUnlock()

		assert.Equal(t, "9002013361_167", got.user)
		assert.Equal(t, "srv-1c", got.host)
		assert.Equal(t, "1CV8C", got.appid)
		assert.Equal(t, int64(10), got.memorycurrent)
		assert.Equal(t, int64(268360299), got.memorytotal)
		assert.Equal(t, int64(112815764), got.readtotal)
		assert.Equal(t, int64(4), got.writecurrent)
		assert.Equal(t, int64(12), got.durationcurrent)
		assert.Equal(t, int64(130), got.durationcurrentdbms)
		assert.Equal(t, int64(59852), got.cputimetotal)
		assert.False(t, got.lastSeen.IsZero())
	})

	t.Run("нечисловое значение показателя читается как ноль", func(t *testing.T) {
		exp := newSessionsDataForTest()
		defer exp.cancel()
		exp.runner = run
		exp.clusterID = "123"

		run.EXPECT().Run(gomock.Any()).DoAndReturn(func(_ *exec.Cmd) (string, error) {
			exp.cancel()
			return sessionRACData("f028ea3e-5402-4f15-8194-34cb70bca0c4", "N/A", "1", "1"), nil
		})

		done := runCollecting(exp, time.Millisecond*25)
		waitCollectingDone(t, done)

		exp.mx.RLock()
		v, ok := exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"]
		require.True(t, ok)
		got := *v
		exp.mx.RUnlock()

		assert.Equal(t, int64(0), got.memorycurrent)
		assert.Equal(t, int64(1), got.readtotal) // остальные поля читаются нормально
	})

	t.Run("пустой duration-current-dbms читается из запасного ключа", func(t *testing.T) {
		exp := newSessionsDataForTest()
		defer exp.cancel()
		exp.runner = run
		exp.clusterID = "123"

		// testDatasession2 не содержит "duration-current-dbms",
		// но содержит "duration current-dbms : 10"
		run.EXPECT().Run(gomock.Any()).DoAndReturn(func(_ *exec.Cmd) (string, error) {
			exp.cancel()
			return testDatasession2(), nil
		})

		done := runCollecting(exp, time.Millisecond*25)
		waitCollectingDone(t, done)

		exp.mx.RLock()
		v, ok := exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"]
		require.True(t, ok)
		got := *v
		exp.mx.RUnlock()

		assert.Equal(t, int64(10), got.durationcurrentdbms)
		assert.Equal(t, int64(0), got.durationcurrent)
	})

	t.Run("повторные опросы накапливают максимум", func(t *testing.T) {
		exp := newSessionsDataForTest()
		defer exp.cancel()
		exp.runner = run
		exp.clusterID = "123"

		start := time.Now()
		// сеанс уже в буфере с прошлых опросов
		exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"] = &sessionsData{
			basename:      "test",
			appid:         "1CV8C",
			host:          "srv-1c",
			user:          "9002013361_167",
			memorycurrent: 100, // выше, чем покажет кластер — должен сохраниться
			writecurrent:  7,   // выше, чем покажет кластер — должен сохраниться
			readtotal:     10,  // ниже, чем покажет кластер — должен вырасти
			sessionid:     "f028ea3e-5402-4f15-8194-34cb70bca0c4",
			lastSeen:      start,
		}

		// первый опрос: текущие показатели меньше того, что уже в буфере
		first := run.EXPECT().Run(gomock.Any()).DoAndReturn(func(_ *exec.Cmd) (string, error) {
			return sessionRACData("590", "5", "20", "4"), nil
		})
		// второй опрос поднимает readtotal до 30 — маркер того, что итерация прошла
		run.EXPECT().Run(gomock.Any()).DoAndReturn(func(_ *exec.Cmd) (string, error) {
			exp.cancel()
			return sessionRACData("590", "150", "30", "4"), nil
		}).After(first)

		runCollecting(exp, time.Millisecond*25)

		// readtotal == 30 достижимо только после второй итерации
		require.Eventually(t, func() bool {
			exp.mx.RLock()
			defer exp.mx.RUnlock()
			v := exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"]
			return v != nil && v.readtotal == int64(30)
		}, 3*time.Second, 10*time.Millisecond, "вторая итерация не отработала")

		exp.mx.RLock()
		v, ok := exp.buff["f028ea3e-5402-4f15-8194-34cb70bca0c4"]
		require.True(t, ok)
		got := *v
		exp.mx.RUnlock()

		assert.Equal(t, int64(150), got.memorycurrent) // 100 → 5 (максимум 100) → 150
		assert.Equal(t, int64(7), got.writecurrent)    // кластер показывал только 4, старый максимум сохранён
		assert.Equal(t, int64(30), got.readtotal)
		assert.Equal(t, "test", got.basename) // идентификаторы сеанса не перезаписываются
		assert.True(t, got.lastSeen.After(start))
	})

	t.Run("остановка по отмене контекста", func(t *testing.T) {
		exp := newSessionsDataForTest()
		defer exp.cancel()
		exp.runner = run
		exp.clusterID = "123"

		// одна итерация начнётся до отмены
		run.EXPECT().Run(gomock.Any()).Return("", nil)

		// длинная задержка: выйти из цикла можно только по ctx.Done
		done := runCollecting(exp, time.Hour)

		time.Sleep(time.Millisecond * 50) // даём циклу начаться
		exp.cancel()

		waitCollectingDone(t, done)
	})
}
