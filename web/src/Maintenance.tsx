import { useEffect, useState, type FormEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  api,
  type Checkpoint,
  type Source,
  type Topic,
  type User,
  type Filter,
  type CoverageGroup,
  topicSlug,
  openTopic,
  sourceNames,
  type RefSet,
  type Report,
} from "./data";

const status: Record<string, string> = {
  queued: "排队中",
  running: "正在采集",
  paused: "已暂停",
  failed: "中断待补",
  done: "已完成",
};
function retrying(r: Checkpoint) {
  return r.status === "queued" && Boolean(r.last_error) && !r.budget_blocked && !r.awaiting_publication;
}
function checkpointStatus(r: Checkpoint) {
  if (r.awaiting_publication) return "待发布复查";
  if (retrying(r)) return "中断退避（待补）";
  if (r.budget_blocked) return "等待额度";
  if (r.status === "done" && r.records === 0) return "已查完（无命中）";
  return status[r.status];
}
export function CoverageSummary() {
  const coverage = useQuery({
    queryKey: ["coverage", topicSlug],
    queryFn: ({ signal }) => api<CoverageGroup[]>("coverage", undefined, signal),
    refetchInterval: 60000,
  });
  const groups = coverage.data || [];
  const interrupted = groups.reduce((n, g) => n + g.interrupted, 0);
  const completed = groups.reduce((n, g) => n + g.completed, 0);
  const paths: Record<string, string> = { query: "宽口检索", feed: "预印本日期目录", oai: "预印本更新", doi: "DOI 补查", volume: "会议卷", issn: "期刊 ISSN" };
  const basis: Record<string, string> = { published: "发表日期", updated: "更新日期", edition: "会议年份" };
  return (
    <section className="coverage-summary" aria-label="采集覆盖进度">
      <details>
        <summary>采集覆盖 <small>{coverage.isPending ? "正在读取…" : coverage.isError ? "读取失败" : `已完成 ${completed} 项任务`}</small></summary>
        {coverage.isError && <p role="alert">{coverage.error.message} <button onClick={() => void coverage.refetch()}>重试</button></p>}
        {coverage.isSuccess && !groups.length && <p>此主题尚未启用采集来源。</p>}
        {groups.map((g) => {
          const counts = [
            g.completed && `完成 ${g.completed} 项（无命中 ${g.empty}）`,
            g.queued && `排队 ${g.queued}`,
            g.running && `采集中 ${g.running}`,
            g.awaiting_publication && `待发布复查 ${g.awaiting_publication}`,
            g.interrupted && `中断待补 ${g.interrupted}`,
          ].filter(Boolean);
          return (
            <div className="coverage-group" key={[g.source, g.venue, g.path, g.basis].join("/")}>
              <div>
                <strong>{g.venue || paths[g.path]}</strong> <small>{g.source} · {basis[g.basis]}</small>
                {g.periods.length > 0 && <p>已查时段 {g.periods.map((p) => p.from + " 至 " + p.to).join("、")}</p>}
              </div>
              <div>{counts.length ? counts.join(" · ") : "尚未安排"}</div>
            </div>
          );
        })}
      </details>
      {interrupted > 0 && <a href="#coverage/interrupted">查看 {interrupted} 项中断待补任务</a>}
    </section>
  );
}
export function Coverage({
  user,
  topic,
  reconfigure,
  interrupted,
}: {
  user: User | null;
  topic: Topic;
  reconfigure: () => void;
  interrupted: boolean;
}) {
  const [rows, setRows] = useState<Checkpoint[]>([]),
    [sources, setSources] = useState<Source[]>([]),
    [msg, setMsg] = useState(""),
    [rev, reload] = useState(0),
    [loading, setLoading] = useState(true),
    [loadError, setLoadError] = useState(""),
    [busy, busySet] = useState(false),
    [more, setMore] = useState(false);
  const admin = user?.role === "maintainer";
  const [creating,setCreating] = useState(false);
  const [sourceText,setSourceText] = useState("");
  const [sourceLimit,showSources] = useState(40);
  const visibleSources = sources.filter((s) => [s.source,s.venue,s.selector].some((v) => v.toLowerCase().includes(sourceText.trim().toLowerCase())));
  const checkpointPath = "checkpoints?limit=50&interrupted=" + interrupted;
  useEffect(() => {
    const c = new AbortController();
    setLoading(true);
    setLoadError("");
    Promise.all([
      api<Checkpoint[]>(checkpointPath, undefined, c.signal),
      api<Source[]>("sources", undefined, c.signal),
    ])
      .then(([r, s]) => {
        setRows(r);
        setMore(r.length === 50);
        setSources(s);
      })
      .catch((e) => {
        if (!c.signal.aborted) setLoadError(e.message);
      })
      .finally(() => { if (!c.signal.aborted) setLoading(false); });
    return () => c.abort();
  }, [rev, checkpointPath]);
  async function act(fn: () => Promise<unknown>, message: string) {
    busySet(true);
    try {
      await fn();
      setMsg(message);
      reload((i) => i + 1);
    } catch (e) {
      setMsg((e as Error).message);
    } finally {
      busySet(false);
    }
  }
  function plan(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget),
      s = sources.find((x) => x.source + " " + x.selector === f.get("scope"));
    void act(
      () =>
        api("plan", {
          mode: f.get("mode"),
          source: s?.source || "",
          selector: s?.selector || "",
          from: f.get("from"),
          to: f.get("to"),
        }),
      "已安排采集，可在下方查看范围和进度",
    );
  }
  return (
    <main className="wide">
      <h1>采集覆盖</h1>
      {admin && (
        <form className="panel" onSubmit={plan}>
          <h2>安排采集</h2>
          <div className="row">
            <label>
              模式
              <select name="mode">
                <option value="incremental">近期增量</option>
                <option value="backfill">历史回溯</option>
              </select>
            </label>
            <label>
              来源与范围
              <select name="scope">
                <option value="">全部已启用范围</option>
                {sources
                  .filter((s) => s.enabled)
                  .map((s) => (
                    <option
                      key={s.source + s.selector}
                      value={s.source + " " + s.selector}
                    >
                      {s.source} · {s.selector}
                    </option>
                  ))}
              </select>
            </label>
            <label>
              开始日期
              <input type="date" name="from" />
            </label>
            <label>
              截止日期
              <input type="date" name="to" />
            </label>
            <button disabled={busy} className="primary">
              安排采集
            </button>
          </div>
        </form>
      )}
      <section className="panel">
        <div className="sectionhead">
          <h2>卷期与时段</h2>
          <div className="actions">
            <a href={interrupted ? "#coverage" : "#coverage/interrupted"}>{interrupted ? "查看全部任务" : "仅看中断待补"}</a>
            <button onClick={() => reload((i) => i + 1)}>刷新进度</button>
          </div>
        </div>
        {loading && <p role="status">正在读取采集进度…</p>}
        {loadError && <p role="alert">{loadError}</p>}
        {!loading && !rows.length && !loadError && <p>{interrupted ? "当前没有中断待补的任务。" : "当前没有已安排的采集任务。"}</p>}
        {rows.map((r) => (
          <div className="job" key={r.id}>
            <div>
              <strong>{r.venue || r.source}</strong>{" "}
              <span className="state">{checkpointStatus(r)}</span>
              <p>
                {r.source} · {r.selector}
              </p>
              <small>
                {r.from} 至 {r.to} · {r.mode === "backfill" ? "回溯" : "增量"} ·
                已存 {r.pages} 页，返回 {r.records} 条
                {r.rejected ? "，异常 " + r.rejected + " 条" : ""}
              </small>
              {r.awaiting_publication ? (
                <p>下次复查 {new Date(r.run_after).toLocaleString()}</p>
              ) : r.last_error && (
                <p className="notice">
                  {r.last_error}{" "}
                  {r.status === "queued"
                    ? "下次可重试 " + new Date(r.run_after).toLocaleString()
                    : ""}
                </p>
              )}
              {r.status === "queued" && !r.last_error && !r.awaiting_publication && Date.parse(r.run_after) > Date.now() && (
                <small>最早可采时间 {new Date(r.run_after).toLocaleString()}</small>
              )}
            </div>
            {admin && (
              <div className="actions">
                {["queued", "running"].includes(r.status) && (
                  <button
                    disabled={busy}
                    onClick={() =>
                      act(
                        () => api("jobs/" + r.id + "/pause", {}),
                        "已暂停，保留下一页位置",
                      )
                    }
                  >
                    暂停
                  </button>
                )}
                {(["paused", "failed"].includes(r.status) || retrying(r)) && (
                  <>
                    <button
                      disabled={busy}
                      onClick={() =>
                        act(
                          () => api("jobs/" + r.id + "/resume", {}),
                          "已恢复排队，将在来源允许时从断点继续",
                        )
                      }
                    >
                      从断点续跑
                    </button>
                    {r.has_cursor && (
                      <button
                        disabled={busy}
                        onClick={() =>
                          act(
                            () =>
                              api("jobs/" + r.id + "/resume?restart=true", {}),
                            "已安排重读此范围",
                          )
                        }
                      >
                        从首页重读
                      </button>
                    )}
                  </>
                )}
              </div>
            )}
          </div>
        ))}
        {more && (
          <button
            onClick={async () => {
              try {
                const v = await api<Checkpoint[]>(
                  checkpointPath + "&before=" + rows.at(-1)?.id,
                );
                setRows([...rows, ...v]);
                setMore(v.length === 50);
              } catch (e) {
                setMsg((e as Error).message);
              }
            }}
          >
            更多任务
          </button>
        )}
      </section>
      <details className="panel">
        <summary>来源与检索配置（{sources.length}）</summary>
        <label>查找来源、载体或检索式
          <input type="search" value={sourceText} onChange={(e) => {setSourceText(e.target.value);showSources(40);}} />
        </label>
        {visibleSources.slice(0,sourceLimit).map((s) => (
          <div className="source" key={s.source + s.selector}>
            <div>
              <b>{s.source}</b> · {s.venue || s.kind}
              <p>{s.selector}</p>
            </div>
            {admin ? (
              <button
                disabled={busy}
                onClick={() =>
                  act(
                    () =>
                      api("sources", {
                        source: s.source,
                        kind: s.kind,
                        selector: s.selector,
                        basis: s.basis,
                        year: s.year || 0,
                        enabled: !s.enabled,
                      }),
                    s.enabled ? "后续计划将跳过此范围" : "已启用此范围",
                  )
                }
              >
                {s.enabled ? "停用" : "启用"}
              </button>
            ) : (
              <span>{s.enabled ? "已启用" : "未启用"}</span>
            )}
          </div>
        ))}
        {visibleSources.length > sourceLimit && <button onClick={() => showSources(sourceLimit+40)}>显示更多来源范围</button>}
        {admin && (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              const f = new FormData(e.currentTarget);
              void act(
                () =>
                  api("sources", {
                    source: f.get("source"),
                    kind: f.get("kind"),
                    selector: f.get("selector"),
                    venue: f.get("venue"),
                    year: Number(f.get("year")),
                    basis: f.get("basis"),
                    enabled: true,
                  }),
                "来源范围已保存",
              );
            }}
          >
            <h3>添加来源范围</h3>
            <div className="row">
              <label>
                来源
                <select name="source">
                  {sourceNames.map((s) => (
                    <option key={s}>{s}</option>
                  ))}
                </select>
              </label>
              <label>
                类型
                <select name="kind">
                  <option value="volume">会议卷</option>
                  <option value="issn">期刊 ISSN</option>
                  <option value="query">检索式</option>
                  <option value="feed">预印本日期目录（范围标识 *）</option>
                  <option value="doi">DOI 补全</option>
                </select>
              </label>
              <label>
                年份（会议卷）
                <input type="number" name="year" />
              </label>
              <label>
                范围标识
                <input required name="selector" />
              </label>
              <label>
                标准载体名（会议或期刊）
                <input name="venue" />
              </label>
              <label>
                增量依据
                <select name="basis">
                  <option value="updated">更新时间</option>
                  <option value="published">发表日期及历史补查</option>
                </select>
              </label>
              <button>保存范围</button>
            </div>
          </form>
        )}
      </details>
      {admin && (
        <details className="panel">
          <summary>主题口径与回溯起点</summary>
          <label>主题操作
            <select value={creating ? "new" : "edit"} onChange={(e) => setCreating(e.target.value==="new")}>
              <option value="edit">编辑当前主题</option><option value="new">新建主题</option>
            </select>
          </label>
          <form key={String(creating)}
            onSubmit={(e) => {
              e.preventDefault();
              const f = new FormData(e.currentTarget);
              void act(async () => {
                let schema;
                try { schema = JSON.parse(String(f.get("schema"))); }
                catch { throw new Error("维度配置的 JSON 格式有误，请检查括号和引号"); }
                const slug = String(f.get("slug") || "");
                await api(creating ? "topics" : "topic", {
                  ...(creating ? {slug,name:f.get("name")} : {}),
                  from: f.get("from"),
                  threshold: Number(f.get("threshold")),
                  rule:f.get("rule"),
                  schema,
                });
                if (creating) { openTopic(slug); return; }
                reconfigure();
              }, creating ? "主题已创建" : "主题配置已保存");
            }}
          >
            {creating && <>
              <label>主题名称<input required name="name" maxLength={100}/></label>
              <label>主题标识（小写字母、数字或连字符）<input required name="slug" maxLength={64} pattern="[a-z0-9]+(-[a-z0-9]+)*"/></label>
              <p>可沿用下方维度或修改。创建后可在「来源与检索配置」添加采集范围。</p>
            </>}
            <label>判读口径<textarea name="rule" rows={2} defaultValue={creating ? "" : topic.rule}/></label>
            <label>
              回溯起点
              <input
                name="from"
                type="date"
                defaultValue={topic.from}
                required
              />
            </label>
            <label>
              Jev 高置信度阈值
              <input
                name="threshold"
                type="number"
                min=".51"
                max="1"
                step=".01"
                defaultValue={topic.threshold}
              />
            </label>
            <label>
              维度与选项（JSON）
              <textarea
                name="schema"
                rows={12}
                defaultValue={JSON.stringify(topic.schema, null, 2)}
              />
            </label>
            <button disabled={busy}>{creating ? "创建主题" : "保存主题配置"}</button>
          </form>
        </details>
      )}
      <p role="status">{msg}</p>
    </main>
  );
}
function parseRefs(text: string) {
  if (text.trimStart().startsWith("[")) return JSON.parse(text);
  return text
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter(Boolean)
    .map((line) => {
      const [v, title = "", venue = "", y = "", reason = ""] = line.split("\t"),
        doi = v.match(
          /^(?:https?:\/\/(?:dx\.)?doi\.org\/|doi:\s*)?(10\.\d{4,9}\/\S+)$/i,
        );
      if (doi)
        return {
          title,
          venue,
          year: Number(y) || 0,
          reason,
          ids: { doi: doi[1] },
        };
      if (/^https?:\/\//.test(v))
        return { url: v, title, venue, year: Number(y) || 0, reason };
      return { title: v, reason: title };
    });
}
export function References({
  filters,topic,
}: {
  filters: Filter; topic:Topic;
}) {
  const labels:Record<string,string> = Object.fromEntries(topic.schema.dimensions.map((d) => [d.key,d.label]));
  labels.status="纳排（按历史口径）";
  const [sets, setSets] = useState<RefSet[]>([]),
    [id, setID] = useState(""),
    [rep, report] = useState<Report | null>(null),
    [msg, message] = useState(""),
    [busy, working] = useState(false),
    [items, paste] = useState(""),
    [reason, choose] = useState(""),
    [offset, page] = useState(0);
  async function refresh(selected?: string) {
    const v = await api<RefSet[]>("references");
    setSets(v);
    setID(selected || v[0]?.id || "");
  }
  useEffect(() => {
    refresh().catch((e) => message(e.message));
  }, []);
  async function act(fn: () => Promise<void>) {
    working(true);
    message("");
    try {
      await fn();
    } catch (e) {
      message((e as Error).message);
    } finally {
      working(false);
    }
  }
  async function compare(
    target: string,
    why: string,
    start: number,
    save: boolean,
  ) {
    const r = await api<Report>("references/" + target + "/report", {
      search: { filters },
      reason: why,
      offset: start,
      save,
    });
    report(r);
    choose(why);
    page(start);
  }
  useEffect(() => {
    let live = true;
    report(null);
    if (id) {
      const c = new AbortController();
      api<Report>(
        "references/" + id + "/report",
        { search: { filters } },
        c.signal,
      )
        .then((r) => {
          if (live) {
            report(r);
            choose("");
            page(0);
          }
        })
        .catch((e) => {
          if (live) message(e.message);
        });
      return () => {
        live = false;
        c.abort();
      };
    }
  }, [id, filters, sets]);
  const rate = (n: number, d: number) =>
    d ? ((100 * n) / d).toFixed(2) + "%" : "暂无可比项";
  return (
    <main className="wide">
      <h1>参照书目查漏</h1>
      <div className="panel">
        <div className="row">
          <label>
            独立参照集
            <select value={id} onChange={(e) => setID(e.target.value)}>
              <option value="">选择参照集</option>
              {sets.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name}（{s.items} 条）
                </option>
              ))}
            </select>
          </label>
          {["llm-agent","biomed-ai","biomed-worldmodel"].includes(topicSlug) && <button
            disabled={busy}
            onClick={() =>
              act(async () => {
                const s = await api<RefSet>("references/historical", {});
                await refresh(s.id);
                message("已载入 " + s.items + " 条独立参照记录");
              })
            }
          >
            载入历史参照书目
          </button>}
          {id && (
            <button
              className="primary"
              disabled={busy}
              onClick={() => act(() => compare(id, reason, 0, true))}
            >
              复算并保存对照
            </button>
          )}
        </div>
        <details>
          <summary>粘贴或导入其他参照书目</summary>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              const f = new FormData(e.currentTarget);
              void act(async () => {
                const s = await api<RefSet>("references", {
                  name: f.get("name"),
                  items: parseRefs(items),
                });
                await refresh(s.id);
                paste("");
              });
            }}
          >
            <label>
              参照集名称
              <input required name="name" />
            </label>
            <label>
              文本或 JSON 文件
              <input
                type="file"
                accept=".txt,.tsv,.json"
                onChange={async (e) => {
                  const f = e.target.files?.[0];
                  if (f) paste(await f.text());
                }}
              />
            </label>
            <label>
              每行一篇，可用制表符分隔 DOI
              或官方链接、题名、载体、年份与入选理由
              <textarea
                required
                rows={4}
                value={items}
                onChange={(e) => paste(e.target.value)}
              />
            </label>
            <button disabled={busy}>导入参照集</button>
          </form>
        </details>
      </div>
      {rep && (
        <>
          <section className="panel">
            <h2>发现找回率</h2>
            <strong className="metric">
              {rate(rep.totals.found, rep.totals.eligible)}
            </strong>
            <p>
              范围内 {rep.totals.eligible} 条，独立采集找回 {rep.totals.found}{" "}
              条。全套共 {rep.totals.all} 条。
            </p>
            {rep.previous && (
              <p>
                上次同条件复算为 {rep.previous.found} / {rep.previous.eligible}
                。
              </p>
            )}
            <h3>纳排与维度一致率</h3>
            {Object.keys(rep.totals.agreement).length === 0 ? (
              <p>尚无完成机器判读且有可比历史结论的匹配论文。</p>
            ) : (
              Object.entries(rep.totals.agreement).map(([k, v]) => (
                <p key={k}>
                  {labels[k] || k}{" "}
                  · {v.equal} / {v.compared}（{rate(v.equal, v.compared)}）
                </p>
              ))
            )}
          </section>
          <section className="panel">
            <div className="sectionhead">
              <h2>逐篇核对</h2>
              <select
                aria-label="漏项原因"
                value={reason}
                disabled={busy}
                onChange={(e) =>
                  act(() => compare(id, e.target.value, 0, false))
                }
              >
                <option value="">全部原因</option>
                {Object.entries(rep.totals.reasons).map(([k, n]) => (
                  <option value={k} key={k}>
                    {k}（{n}）
                  </option>
                ))}
                <option>分类分歧</option>
              </select>
            </div>
            {rep.items.map((x) => (
              <div className="job" key={x.key}>
                <div>
                  <small>
                    {x.key} · {x.reason}
                  </small>
                  <p>
                    {x.paper ? (
                      <a href={"#paper/" + x.paper}>{x.title}</a>
                    ) : (
                      x.title
                    )}
                  </p>
                  {x.differences?.length && (
                    <small>
                      分歧 {x.differences.map((k) => labels[k] || k).join("、")} · 本轮 {x.actual} · 历史{" "}
                      {Object.values(x.expected).flat().join("、")}
                    </small>
                  )}
                </div>
              </div>
            ))}
            <div className="actions">
              <button
                disabled={offset === 0 || busy}
                onClick={() =>
                  act(() => compare(id, reason, offset - 100, false))
                }
              >
                上一页
              </button>
              <span>
                {rep.matching ? offset + 1 : 0}–
                {Math.min(offset + 100, rep.matching)} / {rep.matching}
              </span>
              <button
                disabled={offset + 100 >= rep.matching || busy}
                onClick={() =>
                  act(() => compare(id, reason, offset + 100, false))
                }
              >
                下一页
              </button>
            </div>
          </section>
          <details className="panel">
            <summary>将参照书目另行导入目录</summary>
            <p>
              导入后可以浏览历史条目。只有独立来源也采到的论文才计入找回率。
            </p>
            <button
              disabled={busy}
              onClick={() =>
                act(async () => {
                  await api("references/" + id + "/import", {});
                  message("已安排历史导入，可在采集覆盖查看进度");
                })
              }
            >
              安排历史导入
            </button>
          </details>
        </>
      )}
      <p role="status">{msg}</p>
    </main>
  );
}
