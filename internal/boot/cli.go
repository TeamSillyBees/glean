// Package boot wires the CLI, worker and public read API into one executable.
package boot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/bwmarrin/snowflake"
	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/screen"
	"github.com/teamsillybees/glean/internal/store"
	"github.com/teamsillybees/glean/internal/worker"
)

const usage = "glean migrate | plan | worker | status | pause | resume | papers | show | account | screen | reference | serve\n使用 glean <命令> -h 查看参数。"

func Run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(out, usage)
		return nil
	}
	cmd := args[0]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(out)
	var plan store.PlanOptions
	var workerMode, addr, name, role string
	var concurrency, limit int
	var once, restart, importHistory bool
	var before int64
	switch cmd {
	case "plan", "papers", "status", "show", "reference", "pause", "resume":
		flags.StringVar(&plan.Topic, "topic", store.DefaultTopic, "主题 slug")
	}
	switch cmd {
	case "plan":
		flags.StringVar(&plan.Mode, "mode", "backfill", "backfill 或 incremental")
		flags.StringVar(&plan.From, "from", "", "起始日期，默认按模式选择")
		flags.StringVar(&plan.To, "to", "", "截止日期，默认今天（UTC）")
		flags.StringVar(&plan.Source, "source", "", "仅安排一个来源")
		flags.StringVar(&plan.Selector, "selector", "", "仅安排一个已配置的卷、ISSN 或检索式")
	case "worker":
		flags.StringVar(&workerMode, "mode", "", "只处理 backfill 或 incremental，默认两者都处理")
		flags.IntVar(&concurrency, "workers", 4, "并行工作数")
		flags.BoolVar(&once, "once", false, "处理一个当前可领取的分页后退出")
	case "screen":
		flags.BoolVar(&once, "once", false, "仅推进一个判读步骤")
		flags.StringVar(&workerMode, "mode", "", "可指定 backfill 或 incremental")
	case "status", "papers":
		flags.IntVar(&limit, "limit", 50, "返回条数，最多 200")
		flags.Int64Var(&before, "before", 0, "接上次列表末条 ID 翻页")
	case "resume":
		flags.BoolVar(&restart, "restart", false, "仅当来源游标失效时，从此范围的第一页重读")
	case "reference":
		flags.BoolVar(&importHistory, "import-history", false, "另行安排历史书目导入，参照集始终独立")
	case "account":
		flags.StringVar(&name, "name", "", "新账号名")
		flags.StringVar(&role, "role", "reader", "reader 或 maintainer，密码由 GLEAN_ACCOUNT_PASSWORD 提供")
	case "serve":
		flags.StringVar(&addr, "addr", "127.0.0.1:8080", "HTTP 监听地址")
	case "migrate", "pause", "show":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errors.New("命令参数无效")
	}
	var id int64
	switch cmd {
	case "pause", "resume", "show":
		n, err := strconv.ParseInt(flags.Arg(0), 10, 64)
		if err != nil || n <= 0 || flags.NArg() != 1 {
			return errors.New("请在命令末尾指定一个有效 ID")
		}
		id = n
	default:
		if flags.NArg() != 0 {
			return errors.New("命令含多余的参数")
		}
	}
	if cmd == "screen" && workerMode != "" && workerMode != "backfill" && workerMode != "incremental" {
		return errors.New("判读模式无效")
	}
	if cmd == "worker" && (concurrency < 1 || concurrency > 64 || (workerMode != "" && workerMode != "incremental" && workerMode != "backfill")) {
		return errors.New("worker 需要 1 到 64 个工作协程，mode 可选 backfill 或 incremental")
	}
	if (cmd == "status" || cmd == "papers") && (before < 0 || limit < 1 || limit > 200) {
		return errors.New("请检查翻页 ID 和条数（1 到 200）")
	}
	dsn := os.Getenv("GLEAN_DATABASE_URL")
	if dsn == "" {
		return errors.New("请设置 GLEAN_DATABASE_URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New(store.DBError(err))
	}
	defer db.Close()
	s := &store.Store{DB: db}
	if cmd == "reference" || cmd == "screen" || cmd == "account" || (cmd == "serve" && os.Getenv("GLEAN_NODE_ID") != "") || cmd == "worker" || cmd == "plan" {
		node, err := strconv.ParseInt(os.Getenv("GLEAN_NODE_ID"), 10, 64)
		if err != nil || node < 0 || node > 1023 {
			return errors.New("请为写入进程设置独立的 GLEAN_NODE_ID（0 到 1023）")
		}
		s.IDs, err = snowflake.NewNode(node)
		if err != nil {
			return errors.New("节点编号无效")
		}
	}
	db.SetMaxOpenConns(max(8, concurrency+2))
	enc := json.NewEncoder(out)
	switch cmd {
	case "account":
		err = s.CreateUser(ctx, name, role, os.Getenv("GLEAN_ACCOUNT_PASSWORD"))
		if errors.Is(err, store.ErrInput) {
			return errors.New("请填写账号、角色，并通过环境变量提供至少 12 个字符的密码")
		}
	case "migrate":
		err = store.Migrate(ctx, db)
		if err == nil {
			fmt.Fprintln(out, "数据库迁移已应用")
		}
	case "plan":
		var n int
		n, err = s.Plan(ctx, plan)
		if err == nil {
			fmt.Fprintf(out, "新增 %d 项采集任务\n", n)
		}
	case "worker":
		w := worker.Worker{Store: s, Sources: collect.Registry(collect.Config{Contact: os.Getenv("GLEAN_CONTACT_EMAIL"),
			OpenAlexKey: os.Getenv("GLEAN_OPENALEX_KEY"), SemanticScholarKey: os.Getenv("GLEAN_S2_KEY")})}
		if once {
			var worked bool
			worked, err = w.Step(ctx, workerMode)
			if err == nil {
				if worked {
					fmt.Fprintln(out, "已处理一次领取，请用 status 查看结果")
				} else {
					fmt.Fprintln(out, "当前没有到期且可领取的任务")
				}
			}
		} else {
			err = w.Run(ctx, workerMode, concurrency)
		}
	case "pause", "resume":
		err = s.Change(ctx, plan.Topic, id, cmd, restart)
		if err == nil {
			fmt.Fprintln(out, "任务状态已更新")
		}
	case "status":
		var data []store.Checkpoint
		data, err = s.Checkpoints(ctx, plan.Topic, before, limit, false)
		if err == nil {
			return enc.Encode(data)
		}
	case "papers":
		var data []store.Paper
		data, err = s.Papers(ctx, plan.Topic, before, limit)
		if err == nil {
			return enc.Encode(data)
		}
	case "show":
		var data store.Detail
		data, err = s.Detail(ctx, plan.Topic, id)
		if err == nil {
			return enc.Encode(data)
		}
	case "reference":
		var rs store.RefSet
		rs, err = s.LoadHistorical(ctx, plan.Topic)
		if err == nil && importHistory {
			_, err = s.PlanHistory(ctx, plan.Topic, rs.ID)
		}
		if err == nil {
			return enc.Encode(rs)
		}
		if errors.Is(err, store.ErrBaseline) {
			return err
		}
	case "screen":
		w := screen.Worker{Store: s, Config: screen.Environment()}
		if once {
			_, err = w.Step(ctx, workerMode)
		} else {
			err = w.Run(ctx, workerMode)
		}
	case "serve":
		return serve(ctx, s, addr)
	}
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	if errors.Is(err, store.ErrScopes) || errors.Is(err, store.ErrPlan) || errors.Is(err, store.ErrJobState) {
		return err
	}
	return errors.New(store.DBError(err))
}
