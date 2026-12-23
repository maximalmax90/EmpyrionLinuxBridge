package watchdog

import (
	"fmt"
	"log"
	"sync"
	"time"

	"elb/daemon/internal/config"
	"elb/daemon/internal/notify"
	"elb/daemon/internal/safego"
	"elb/daemon/internal/serverctl"
	"elb/daemon/internal/settings"
)

const StartupGrace = 90 * time.Second

const HangThreshold = 3 * time.Minute

const pollInterval = 20 * time.Second

type Health struct {
	serverctl.Status
	Hung     bool      `json:"hung"`
	BadSince time.Time `json:"badSince,omitempty"`
}

var (
	mu           sync.Mutex
	badSince     time.Time
	cachedHealth Health
	lastVersion  string
)

func Check(cfg config.Config) Health {
	st := serverctl.GetStatus(cfg)

	mu.Lock()
	defer mu.Unlock()

	if st.Version != "" {
		lastVersion = st.Version
	} else if lastVersion != "" {
		st.Version = lastVersion
	}

	bad := st.Active && !st.TelnetOK
	if !bad {
		badSince = time.Time{}
		cachedHealth = Health{Status: st}
		return cachedHealth
	}
	if badSince.IsZero() {
		badSince = time.Now()

		if s, err := settings.Load(cfg.SettingsFile); err != nil {
			log.Printf("watchdog: could not read settings for LogHangs (defaulting to enabled): %v", err)
			go writeDiagnostics(cfg, badSince)
		} else if s.Watchdog.LogHangsEnabled() {
			go writeDiagnostics(cfg, badSince)
		}
	}

	hung := serverctl.TimeSinceLastAction() > StartupGrace && time.Since(badSince) > HangThreshold
	cachedHealth = Health{Status: st, Hung: hung, BadSince: badSince}
	return cachedHealth
}

func CachedHealth() Health {
	mu.Lock()
	defer mu.Unlock()
	return cachedHealth
}

func (h Health) Ready() bool {
	return h.Active && h.TelnetOK && serverctl.TimeSinceLastAction() > pollInterval
}

type ModHooks struct {
	OnlinePlayers func() (int, error)

	SaveAndExit func() error
}

func RunWatchdog(cfg config.Config, mod ModHooks) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	wasHung := false

	isolatedTelnet := false
	restartedThisEpisode := false
	for {
		safego.Tick("watchdog.RunWatchdog", func() {
			h := Check(cfg)
			if h.Hung && !wasHung {
				log.Printf("watchdog: %s looks hung — Active=%v TelnetOK=%v, unresponsive since %s",
					cfg.SystemdUnit, h.Active, h.TelnetOK, h.BadSince.Format(time.RFC3339))
				restartedThisEpisode = false
				_, err := onlinePlayers(mod)
				isolatedTelnet = err == nil
				if isolatedTelnet {
					log.Printf("watchdog: %s telnet unresponsive, but mod API (another HTTP port of the same process) is alive — isolated telnet console failure, not an engine hang; will restart only when no players are online (if AutoRestartOnHang is enabled)", cfg.SystemdUnit)
					if err := notify.Add(cfg, notify.LevelWarning, fmt.Sprintf(
						"Консоль сервера %s не отвечает (с %s), игра при этом работает. Если включён автоперезапуск при зависании, сервер перезапустится, когда на нём не будет игроков", cfg.SystemdUnit, h.BadSince.Format("2006-01-02 15:04:05"))); err != nil {
						log.Printf("watchdog: notify: %v", err)
					}
				} else {

					if err := notify.Add(cfg, notify.LevelCritical, fmt.Sprintf(
						"Сервер %s похож на зависший (не отвечает с %s)", cfg.SystemdUnit, h.BadSince.Format("2006-01-02 15:04:05"))); err != nil {
						log.Printf("watchdog: notify: %v", err)
					}
					if autoRestartEnabled(cfg) {
						log.Printf("watchdog: AutoRestartOnHang is enabled — restarting %s", cfg.SystemdUnit)
						restartAndNotify(cfg, fmt.Sprintf("Сервер %s завис и был автоматически перезапущен", cfg.SystemdUnit))
					}
				}
			}
			if h.Hung && isolatedTelnet && !restartedThisEpisode && autoRestartEnabled(cfg) {
				if n, err := onlinePlayers(mod); shouldRestartIsolated(n, err) {
					restartedThisEpisode = true
					log.Printf("watchdog: %s telnet still unresponsive and no players online — saving via mod API and restarting", cfg.SystemdUnit)
					if mod.SaveAndExit != nil {
						if err := mod.SaveAndExit(); err != nil {
							log.Printf("watchdog: saveandexit via mod API failed (restart will stop the server without a save command): %v", err)
						}
					}
					restartAndNotify(cfg, fmt.Sprintf("Консоль сервера %s не отвечала — сервер автоматически перезапущен (игроков не было)", cfg.SystemdUnit))
				}
			}
			if !h.Hung {
				isolatedTelnet = false
				restartedThisEpisode = false
			}
			wasHung = h.Hung
		})
		<-ticker.C
	}
}

func shouldRestartIsolated(online int, err error) bool {
	return err == nil && online == 0
}

func onlinePlayers(mod ModHooks) (int, error) {
	if mod.OnlinePlayers == nil {
		return 0, fmt.Errorf("no mod hook")
	}
	return mod.OnlinePlayers()
}

func autoRestartEnabled(cfg config.Config) bool {
	s, err := settings.Load(cfg.SettingsFile)
	if err != nil {
		log.Printf("watchdog: could not read settings for AutoRestartOnHang: %v", err)
		return false
	}
	return s.Watchdog.AutoRestartOnHang
}

func restartAndNotify(cfg config.Config, okMessage string) {
	if err := serverctl.Restart(cfg.SystemdUnit); err != nil {
		log.Printf("watchdog: restart failed: %v", err)
		if err := notify.Add(cfg, notify.LevelCritical, fmt.Sprintf(
			"Автоматический перезапуск сервера %s НЕ удался: %v", cfg.SystemdUnit, err)); err != nil {
			log.Printf("watchdog: notify: %v", err)
		}
		return
	}
	if err := notify.Add(cfg, notify.LevelWarning, okMessage); err != nil {
		log.Printf("watchdog: notify: %v", err)
	}
}
