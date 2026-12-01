import { useState, useEffect, type FormEvent } from "react";
import {
  api,
  date,
  options,
  readings,
  type Detail,
  type Personal,
  type Reading,
  type Topic,
  type User,
  type Verdict,
} from "./data";
import { External } from "./ui";
const dateLabels = {
  print_date: "正式见刊",
  online_date: "在线发表",
  preprint_date: "预印本公开",
} as const;
const fieldLabels: Record<string, string> = {
  title: "原题", authors: "作者", venue: "载体", track: "分轨", published: "发表日期", ...dateLabels,
};
type Props = {
  id: string;
  back: () => void;
  topic: Topic;
  user: User | null;
  personal: Personal;
  save: (p: Reading) => Promise<void>;
  changed: () => void;
};
export function Paper({
  id,
  back,
  topic,
  user,
  personal,
  save,
  changed,
}: Props) {
  const [p, set] = useState<Detail | null>(null),
    [message, setMessage] = useState(""),
    [version, reload] = useState(0),
    [busy, busySet] = useState(false);
  useEffect(() => {
    const c = new AbortController();
    set(null);
    setMessage("");
    api<Detail>("papers/" + id, undefined, c.signal)
      .then(set)
      .catch((e) => {
        if (!c.signal.aborted) setMessage(e.message);
      });
    return () => c.abort();
  }, [id, version]);
  async function run(
    action: () => Promise<unknown>,
    msg: string,
    refresh = false,
  ) {
    busySet(true);
    setMessage("");
    try {
      await action();
      setMessage(msg);
      if (refresh) {
        reload((i) => i + 1);
        changed();
      }
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      busySet(false);
    }
  }
  const backLink = (
    <button className="text back" onClick={back}>
      ← 返回列表
    </button>
  );
  if (!p)
    return (
      <main className="reader">
        {backLink}
        <p role="status">{message || "正在读取论文…"}</p>
      </main>
    );
  const a = p.assessment,
    review = a?.review || {},
    card = a?.card?.card,
    reading = personal.papers.find((x) => x.paper === p.id);
  const label = (s?: string) => s || "待核";
  const dates = (Object.keys(dateLabels) as (keyof typeof dateLabels)[])
    .filter((field) => p[field])
    .map((field) => dateLabels[field] + " " + p[field]);
  if (p.published && ![p.online_date, p.print_date, p.preprint_date].includes(p.published))
    dates.push("发表日期 " + p.published);
  const statusInDates = (p.publication_status === "正式见刊" && p.print_date)
    || (p.publication_status === "在线发表" && p.online_date)
    || (p.publication_status === "预印本" && p.preprint_date);
  return (
    <main className="reader">
      {backLink}
      <article>
        <div className="meta">
          {[label(p.canonical_venue || p.venue), p.track, !statusInDates && p.publication_status].filter(Boolean).join(" · ")}
        </div>
        {dates.length > 0 && <p className="publication-dates">{dates.join(" · ")}</p>}
        <h1
          tabIndex={-1}
          id="paper-heading"
          ref={(el) => {
            if (el && document.activeElement === document.body) el.focus();
          }}
        >
          {p.title || "题名待核"}
        </h1>
        {review.title_zh && <p className="subtitle">{review.title_zh}</p>}
        <p>{p.authors?.join(" · ") || "作者待补"}</p>
        <div className="identifiers">
          {Object.entries(p.identifiers).map(([k, v]) => (
            <span key={k}>
              {k} <b>{v}</b>
            </span>
          ))}
        </div>
        <section>
          <h2>摘要与判读</h2>
          {p.abstract?.text ? (
            <>
              <p>{p.abstract.text}</p>
              <small>
                <External url={p.abstract.url}>{p.abstract.source}</External> ·{" "}
                {p.abstract.license}
              </small>
            </>
          ) : (
            <p className="muted">
              暂缺可公开展示的摘要。可在下方来源查看原文。
            </p>
          )}
          {review.summary && <p>{review.summary}</p>}
          {!!a?.routing?.length && <details>
            <summary>本主题学科分流记录（{a.routing.length}）</summary>
            {a.routing.map((r,i) => <p key={i}>{date(r.at)} · {r.reason}{r.categories?.length ? " · "+r.categories.join("、") : ""}</p>)}
          </details>}
          <p>
            {label(review.status)} · {review.depth || "仅题录"}
            {a?.manual ? " · 人工结论" : ""}
          </p>
          {review.facets && (
            <dl>
              {topic.schema.dimensions.map((d) => (
                <div key={d.key}>
                  <dt>{d.label}</dt>
                  <dd>
                    {review.facets?.[d.key]?.join("、") || d.pendingValue}
                  </dd>
                </div>
              ))}
            </dl>
          )}
        </section>
        <section>
          <h2>各来源原值</h2>
          {p.has_field_conflict && (
            <p className="notice">跨源信息待核。可并列核对日期、载体和分轨。</p>
          )}
          <div className="observations">
            {p.observations.map((o, i) => (
              <div key={o.source + o.key + i}>
                <h3>
                  <External url={o.url}>{o.source}</External>
                </h3>
                <small>
                  {o.key} {o.version}
                </small>
                <p>{o.title}</p>
                <small>
                  {Object.entries(o.identifiers || {})
                    .map(([k, v]) => k + " " + v)
                    .join(" · ")}
                </small>
                <p>{o.authors?.join("、")}</p>
                <p>
                  {label(o.venue)} · {label(o.track)}
                </p>
                <dl>
                  {[
                    ["发表", o.published],
                    ["预印本", o.preprint_date],
                    ["在线", o.online_date],
                    ["见刊", o.print_date],
                  ]
                    .filter(([, v]) => v)
                    .map(([k, v]) => (
                      <div key={k}>
                        <dt>{k}</dt>
                        <dd>{v}</dd>
                      </div>
                    ))}
                </dl>
                <small>获取于 {date(o.fetched_at)}</small>
                {o.abstract && (
                  <details>
                    <summary>来源摘要</summary>
                    <p>{o.abstract}</p>
                  </details>
                )}
              </div>
            ))}
          </div>
        </section>
        {p.related.length > 0 && (
          <section>
            <h2>关联版本</h2>
            {p.related.map((r) => (
              <a key={r.id} href={"#paper/" + r.id}>
                {r.kind === "preprint_of" ? "查看正式版" : "查看预印本"} ↗{" "}
              </a>
            ))}
          </section>
        )}
        {Boolean(p.similar?.length) && (
          <section>
            <h2>疑似同篇待核</h2>
            <p>这些条目的题名相同，暂缺共享标识。</p>
            {p.similar?.map((r) => (
              <p key={r.id}>
                <a href={"#paper/" + r.id}>核对同题名条目 {r.id}</a>
              </p>
            ))}
          </section>
        )}
        <section>
          <h2>我的阅读记录</h2>
          <form
            key={id + String(reading?.updated)}
            onSubmit={(e) => {
              e.preventDefault();
              const f = new FormData(e.currentTarget);
              void run(
                () =>
                  save({
                    paper: p.id,
                    reading: String(f.get("reading")),
                    tags: [
                      ...new Set(
                        String(f.get("tags"))
                          .split(/[,，、]/)
                          .map((x) => x.trim())
                          .filter(Boolean),
                      ),
                    ],
                    updated: new Date().toISOString(),
                  }),
                "阅读记录已保存",
              );
            }}
          >
            <div className="row">
              <label>
                阅读状态
                <select
                  name="reading"
                  defaultValue={reading?.reading || "未读"}
                >
                  {readings.map((x) => (
                    <option key={x}>{x}</option>
                  ))}
                </select>
              </label>
              <label>
                个人标签
                <input
                  name="tags"
                  defaultValue={reading?.tags.join("，")}
                  placeholder="多个标签用逗号分开"
                />
              </label>
              <button disabled={busy}>保存阅读记录</button>
            </div>
          </form>
        </section>
        {a?.corrections?.length ? (
          <section>
            <h2>书目纠错记录</h2>
            {a.corrections.map((x, i) => (
              <p key={i}>
                {fieldLabels[x.field] || x.field} · {String(x.value)} · {x.reason}
              </p>
            ))}
          </section>
        ) : null}
        {user?.role === "maintainer" && (
          <section>
            <h2>维护判读</h2>
            <p>
              {a?.stage} ·{" "}
              {a?.message ||
                {
                  done: "已完成",
                  queued: "等待判读",
                  running: "正在判读",
                  waiting: "等待重试",
                }[a?.status || ""] ||
                "等待判读"}
            </p>
            {card && (
              <div className="decision">
                <h3>建议 · {a?.card?.status}</h3>
                <p>{card.reason}</p>
                <dl>
                  {[
                    ["支持依据", card.for],
                    ["相反依据", card.against],
                    ["原文摘录", card.quote],
                    ["核查位置", card.check],
                  ].map(([k, v]) => (
                    <div key={k}>
                      <dt>{k}</dt>
                      <dd>{v || "无摘录"}</dd>
                    </div>
                  ))}
                </dl>
                {card.links?.map((url) => (
                  <p key={url}>
                    <External url={url}>{url}</External>
                  </p>
                ))}
                <button
                  className="primary"
                  disabled={busy}
                  onClick={() =>
                    run(
                      () => api("papers/" + id + "/decision", { adopt: true }),
                      "已采纳建议",
                      true,
                    )
                  }
                >
                  采纳建议
                </button>
              </div>
            )}
            <details>
              <summary>人工改判</summary>
              <VerdictForm
                topic={topic}
                base={a?.card || review}
                submit={(v, reason) =>
                  run(
                    () =>
                      api("papers/" + id + "/decision", { verdict: v, reason }),
                    "人工结论已保存",
                    true,
                  )
                }
                busy={busy}
              />
            </details>
            <details>
              <summary>纠正书目字段</summary>
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  const f = new FormData(e.currentTarget),
                    field = String(f.get("field")),
                    v = String(f.get("value"));
                  void run(
                    () =>
                      api("papers/" + id + "/correction", {
                        field,
                        value:
                          field === "authors"
                            ? v.split(/[，,、]/).map((s) => s.trim())
                            : v,
                        reason: f.get("reason"),
                      }),
                    "纠错已保存",
                    true,
                  );
                }}
              >
                <label>
                  字段
                  <select name="field">
                    {Object.entries(fieldLabels).map(([v, l]) => (
                      <option key={v} value={v}>
                        {l}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  正确值
                  <input name="value" required />
                </label>
                <label>
                  修改依据
                  <input name="reason" required />
                </label>
                <button disabled={busy}>保存纠错</button>
              </form>
            </details>
            {!a?.manual && (
              <button
                disabled={busy}
                onClick={() =>
                  run(
                    () => api("papers/" + id + "/rescreen", {}),
                    "已安排重新判读",
                    true,
                  )
                }
              >
                重新判读
              </button>
            )}
          </section>
        )}
        <p role="status">{message}</p>
      </article>
    </main>
  );
}
function VerdictForm({
  topic,
  base,
  submit,
  busy,
}: {
  topic: Topic;
  base: Partial<Verdict>;
  submit: (v: Verdict, reason: string) => Promise<void>;
  busy: boolean;
}) {
  function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget),
      facets: Record<string, string[]> = {};
    for (const d of topic.schema.dimensions)
      facets[d.key] = f.getAll("facet:" + d.key).map(String);
    void submit(
      {
        status: String(f.get("status")),
        paper_type: String(f.get("type")),
        title_zh: String(f.get("title")),
        summary: String(f.get("summary")),
        depth: String(f.get("depth")),
        facets,
      },
      String(f.get("reason")),
    );
  }
  return (
    <form onSubmit={save}>
      <label>
        收录状态
        <select name="status" defaultValue={base.status || "待核实"}>
          {topic.statuses.map((x) => (
            <option key={x}>{x}</option>
          ))}
        </select>
      </label>
      <label>
        论文类型
        <select name="type" defaultValue={base.paper_type || "待核"}>
          {topic.types.map((x) => (
            <option key={x}>{x}</option>
          ))}
        </select>
      </label>
      {topic.schema.dimensions.map((d) => (
        <label key={d.key}>
          {d.label}
          <select
            required
            name={"facet:" + d.key}
            multiple={d.multiSelect}
            defaultValue={
              d.multiSelect
                ? base.facets?.[d.key] || [d.pendingValue]
                : base.facets?.[d.key]?.[0] || d.pendingValue
            }
          >
            {options(d).map((v) => (
              <option key={v}>{v}</option>
            ))}
          </select>
        </label>
      ))}
      <label>
        中文题名
        <input name="title" defaultValue={base.title_zh} />
      </label>
      <label>
        方法要点
        <textarea name="summary" defaultValue={base.summary} />
      </label>
      <label>
        核验材料
        <select name="depth" defaultValue={base.depth || "仅题录"}>
          {["仅题录", "已读摘要", "已核正文"].map((x) => (
            <option key={x}>{x}</option>
          ))}
        </select>
      </label>
      <label>
        改判依据
        <input name="reason" required />
      </label>
      <button className="primary" disabled={busy}>
        保存人工结论
      </button>
    </form>
  );
}
