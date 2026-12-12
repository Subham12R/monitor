package collect

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"monitor/internal/config"
	"monitor/internal/model"
)

const dbTimeout = 5 * time.Second

// ---------- Postgres: SELECT 1 + pg_stat_activity ----------

type Postgres struct {
	names []string
	dbs   []*sql.DB
}

func NewPostgres(targets []config.DSNTarget) (*Postgres, error) {
	p := &Postgres{}
	for _, t := range targets {
		db, err := sql.Open("pgx", t.DSN)
		if err != nil {
			return nil, fmt.Errorf("postgres %q: %w", t.Name, err)
		}
		db.SetMaxOpenConns(2)
		db.SetConnMaxIdleTime(5 * time.Minute)
		p.names = append(p.names, t.Name)
		p.dbs = append(p.dbs, db)
	}
	return p, nil
}

func (p *Postgres) Collect(ctx context.Context) []model.Result {
	return parallel(len(p.dbs), 8, func(i int) model.Result {
		r := model.NewResult("postgres:"+p.names[i], model.KindPostgres, p.names[i])
		cctx, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		db := p.dbs[i]
		start := time.Now()
		var one int
		if err := db.QueryRowContext(cctx, "SELECT 1").Scan(&one); err != nil {
			r.Fail(shortErr(err))
			return r
		}
		r.Set("latency_ms", float64(time.Since(start).Microseconds())/1000)
		var conns, max int
		if err := db.QueryRowContext(cctx, "SELECT count(*) FROM pg_stat_activity").Scan(&conns); err == nil {
			r.Set("connections", float64(conns))
		}
		if err := db.QueryRowContext(cctx, "SELECT current_setting('max_connections')::int").Scan(&max); err == nil {
			r.Set("max_connections", float64(max))
		}
		var ver string
		if err := db.QueryRowContext(cctx, "SHOW server_version").Scan(&ver); err == nil {
			r.Info["version"] = strings.Fields(ver)[0]
		}
		return r
	})
}

// ---------- Redis: PING + INFO over raw RESP, no driver needed ----------

type Redis struct{ targets []config.RedisTarget }

func NewRedis(targets []config.RedisTarget) *Redis { return &Redis{targets: targets} }

func (rd *Redis) Collect(ctx context.Context) []model.Result {
	return parallel(len(rd.targets), 8, func(i int) model.Result {
		t := rd.targets[i]
		r := model.NewResult("redis:"+t.Name, model.KindRedis, t.Name)
		if err := redisCheck(ctx, t, &r); err != nil {
			r.Fail(shortErr(err))
		}
		return r
	})
}

func redisCheck(ctx context.Context, t config.RedisTarget, r *model.Result) error {
	cctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(cctx, "tcp", t.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := cctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	br := bufio.NewReader(conn)
	cmd := func(args ...string) (string, error) {
		var b strings.Builder
		fmt.Fprintf(&b, "*%d\r\n", len(args))
		for _, a := range args {
			fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
		}
		if _, err := conn.Write([]byte(b.String())); err != nil {
			return "", err
		}
		return readRESP(br)
	}
	if t.Password != "" {
		if _, err := cmd("AUTH", t.Password); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
	}
	start := time.Now()
	pong, err := cmd("PING")
	if err != nil {
		return err
	}
	if pong != "PONG" {
		return fmt.Errorf("unexpected PING reply %q", pong)
	}
	r.Set("latency_ms", float64(time.Since(start).Microseconds())/1000)
	info, err := cmd("INFO")
	if err != nil {
		return nil // PING worked; INFO may be disabled by ACLs
	}
	for _, line := range strings.Split(info, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		switch k {
		case "connected_clients", "used_memory", "maxmemory", "uptime_in_seconds":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				switch k {
				case "connected_clients":
					r.Set("clients", f)
				case "used_memory":
					r.Set("mem_mb", f/(1<<20))
				case "maxmemory":
					if f > 0 {
						r.Set("maxmem_mb", f/(1<<20))
					}
				case "uptime_in_seconds":
					r.Set("uptime_s", f)
				}
			}
		case "redis_version":
			r.Info["version"] = v
		case "role":
			r.Info["role"] = v
		}
	}
	return nil
}

// readRESP reads one simple-string, error, integer or bulk-string reply.
func readRESP(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", fmt.Errorf("empty reply")
	}
	switch line[0] {
	case '+', ':':
		return line[1:], nil
	case '-':
		return "", fmt.Errorf("redis: %s", line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil || n < 0 {
			return "", err
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return "", err
		}
		return string(buf[:n]), nil
	}
	return "", fmt.Errorf("unsupported reply %q", line[:1])
}

// ---------- MongoDB: ping + serverStatus connections ----------

type Mongo struct {
	names   []string
	clients []*mongo.Client
}

func NewMongo(targets []config.DSNTarget) (*Mongo, error) {
	m := &Mongo{}
	for _, t := range targets {
		opts := options.Client().ApplyURI(t.DSN).
			SetServerSelectionTimeout(dbTimeout).
			SetConnectTimeout(dbTimeout).
			SetMaxPoolSize(2).
			SetAppName("monitor")
		c, err := mongo.Connect(opts)
		if err != nil {
			return nil, fmt.Errorf("mongo %q: %w", t.Name, err)
		}
		m.names = append(m.names, t.Name)
		m.clients = append(m.clients, c)
	}
	return m, nil
}

func (m *Mongo) Collect(ctx context.Context) []model.Result {
	return parallel(len(m.clients), 8, func(i int) model.Result {
		r := model.NewResult("mongo:"+m.names[i], model.KindMongo, m.names[i])
		cctx, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		admin := m.clients[i].Database("admin")
		start := time.Now()
		if err := admin.RunCommand(cctx, bson.D{{Key: "ping", Value: 1}}).Err(); err != nil {
			r.Fail(shortErr(err))
			return r
		}
		r.Set("latency_ms", float64(time.Since(start).Microseconds())/1000)
		var st struct {
			Version     string  `bson:"version"`
			Uptime      float64 `bson:"uptime"`
			Connections struct {
				Current   float64 `bson:"current"`
				Available float64 `bson:"available"`
			} `bson:"connections"`
		}
		if err := admin.RunCommand(cctx, bson.D{{Key: "serverStatus", Value: 1}}).Decode(&st); err == nil {
			r.Set("connections", st.Connections.Current)
			if st.Connections.Available > 0 {
				r.Set("max_connections", st.Connections.Current+st.Connections.Available)
			}
			r.Set("uptime_s", st.Uptime)
			r.Info["version"] = st.Version
		}
		return r
	})
}
