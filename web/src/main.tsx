import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import {
  api,
  date,
  emptyPersonal,
  localData,
  topicSlug,
  openTopic,
  topicFilters,
  rememberFilters,
  type Filter,
  type Topic,
  type User,
  type Result,
  type Personal,
  type Reading,
  type Source,
} from "./data";
import { Filters } from "./Filters";
import { Paper } from "./Paper";
import { Coverage, CoverageSummary, References } from "./Maintenance";
import { Login, Modal } from "./ui";
import "./style.css";

const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false } },
});
const blank: Result = { papers: [], total: 0, counts: {} };
const sortNames: Record<string, string> = {
  published: "近期发表",
  discovery: "本次新发现",
  changes: "版本变化",
};
function App() {
  const topics = useQuery({
    queryKey: ["topics"],
    queryFn: ({ signal }) => api<{slug:string;name:string}[]>("topics",undefined,signal),
  });
  const [lastVisit] = useState(
    () => localStorage.getItem("glean.lastVisit." + topicSlug) || "",
  );
  useEffect(() => {
    localStorage.setItem("glean.lastVisit." + topicSlug, new Date().toISOString());
  }, []);
  const [topic, setTopic] = useState<Topic | null>(null),
    [venues, setVenues] = useState<string[]>([]);
  const session = useQuery({
    queryKey: ["session"],
    queryFn: ({ signal }) => api<User | null>("session", undefined, signal),
    staleTime: Infinity,
  });
  const user = session.data ?? null;
  const setUser = (u: User | null) => queryClient.setQueryData(["session"], u);
  const [guest, setGuest] = useState(localData),
    [account, setAccount] = useState<Personal>(emptyPersonal),
    [merge, setMerge] = useState(false),
    [mergeError, setMergeError] = useState(""),
    [login, setLogin] = useState(false);
  const [initialFilters] = useState(topicFilters);
  const [route, navigate] = useState(location.hash),
    [filter, setFilter] = useState<Filter>(initialFilters.filter),
    [queryText, setQueryText] = useState(filter.q),
    [history, setHistory] = useState<Filter[]>(initialFilters.history);
  useEffect(() => { rememberFilters(filter,history); }, [filter,history]);
  const typing = useRef(false);
  const resultCount = useRef<HTMLDivElement>(null);
  function change(next: Filter, editingQuery = false) {
    if (JSON.stringify(next) === JSON.stringify(filter)) return;
    if (!(editingQuery && typing.current)) setHistory((past) => [...past.slice(-19), filter]);
    typing.current = editingQuery;
    setFilter(next);
  }
  function undoFilter() {
    const previous = history.at(-1);
    if (!previous) return;
    typing.current = false;
    setHistory(history.slice(0, -1));
    setFilter(previous);
    setQueryText(previous.q);
    resultCount.current?.focus();
  }
  const [notice, msg] = useState(""),
    [topicError, setTopicError] = useState(""),
    [saveView, saveDialog] = useState(false),
    [drawer, setDrawer] = useState(false);
  const [saving, setSaving] = useState(false);
  const owner = useRef(""),
    place = useRef({ y: 0, anchor: "", route: "" });
  const personal = user ? account : guest;
  const views = personal.views.filter((v) => (v.topic || "llm-agent") === topicSlug);
  const paper = route.startsWith("#paper/") ? route.slice(7) : "",
    interrupted = route === "#coverage/interrupted",
    coverage = route === "#coverage" || interrupted,
    refs = route === "#references",
    home = !paper && !coverage && !refs;
  useEffect(() => {
    const timer = setTimeout(() => setQueryText(filter.q), 120);
    return () => clearTimeout(timer);
  }, [filter.q]);
  const criteria = { ...filter, q: queryText };
  const guestMarks = user ? undefined : guest.papers;
  const search = useInfiniteQuery({
    queryKey: ["papers", topicSlug, user?.id || "", criteria, guestMarks],
    enabled: session.isSuccess,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      api<Result>(
        "search",
        { filters: criteria, marks: guestMarks, cursor: pageParam },
        signal,
      ),
    getNextPageParam: (last) => last.next || undefined,
    refetchInterval: home ? 60000 : false,
  });
  const result = search.data?.pages[0] || blank;
  const papers = search.data?.pages.flatMap((page) => page.papers) || [];
  const loading =
    search.isPending || search.isFetchingNextPage || filter.q !== queryText;
  function refreshTopic() {
    setTopicError("");
    api<Topic>("topic")
      .then(setTopic)
      .catch((e) => setTopicError(e.message));
    api<Source[]>("sources")
      .then((v) =>
        setVenues([...new Set(v.map((s) => s.venue).filter(Boolean))]),
      )
      .catch((e) => msg(e.message));
  }
  useEffect(() => {
    refreshTopic();
  }, []);
  useEffect(() => {
    owner.current = user?.id || "";
    let live = true;
    setAccount(emptyPersonal());
    setMergeError("");
    if (user)
      api<Personal>("personal")
        .then((p) => {
          if (live) {
            setAccount(p);
            const have = localData();
            setMerge(
              Boolean(have.papers.length || have.views.length) &&
                sessionStorage.getItem("glean.dismiss." + user.id) !== "1",
            );
          }
        })
        .catch((e) => {
          if (live) msg(e.message);
        });
    return () => {
      live = false;
    };
  }, [user]);
  useEffect(() => {
    function onRoute() {
      navigate(location.hash);
      setDrawer(false);
      msg("");
      if (location.hash.startsWith("#paper/")) {
        window.scrollTo(0, 0);
      } else {
        requestAnimationFrame(() => {
          if (place.current.anchor && place.current.route === location.hash) {
            document
              .getElementById(place.current.anchor)
              ?.focus({ preventScroll: true });
            window.scrollTo(0, place.current.y);
          } else window.scrollTo(0, 0);
        });
      }
    }
    window.addEventListener("hashchange", onRoute);
    return () => window.removeEventListener("hashchange", onRoute);
  }, []);
  async function persist(part: Personal) {
    if (user) {
      const id = user.id;
      await api("personal", part);
      if (part.papers.length) {
        void queryClient.invalidateQueries({ queryKey: ["papers", topicSlug, id] });
      }
      const p = await api<Personal>("personal");
      if (owner.current === id) setAccount(p);
    } else {
      const old = localData(),
        p = {
          papers: [
            ...old.papers.filter(
              (x) => !part.papers.some((y) => x.paper === y.paper),
            ),
            ...part.papers,
          ],
          views: [
            ...old.views.filter(
              (x) => !part.views.some((y) => x.name === y.name && (x.topic || "llm-agent") === (y.topic || "llm-agent")),
            ),
            ...part.views,
          ],
        };
      localStorage.setItem("glean.personal.v1", JSON.stringify(p));
      setGuest(p);
    }
  }
  async function record(r: Reading) {
    await persist({ papers: [r], views: [] });
  }
  async function mergeLocal() {
    setSaving(true);
    setMergeError("");
    try {
      await persist(localData());
      localStorage.removeItem("glean.personal.v1");
      setGuest(emptyPersonal());
      setMerge(false);
      msg("已将本机记录合并到账号");
    } catch (e) {
      setMergeError((e as Error).message);
    } finally {
      setSaving(false);
    }
  }
  function back() {
    if (place.current.anchor) {
      location.hash = place.current.route;
      return;
    }
    location.hash = "";
  }
  const facetPanel = topic && (
    <Filters
      value={filter}
      change={change}
      topic={topic}
      counts={result.counts}
      personal={personal}
      venues={venues}
    />
  );
  const chips: { label: string; remove: () => void }[] = [];
  if (filter.since)
    chips.push({
      label: "上次打开后 · " + new Date(filter.since).toLocaleString(),
      remove: () => change({ ...filter, since: undefined }),
    });
  for (const mode of ["include", "exclude"] as const) {
    for (const [key, vs] of Object.entries(filter[mode] || {})) {
      for (const v of vs) {
        chips.push({
          label: (mode === "exclude" ? "排除 " : "") + v,
          remove: () =>
            change({
              ...filter,
              [mode]: { ...filter[mode], [key]: vs.filter((x) => x !== v) },
            }),
        });
      }
    }
  }
  for (const [key, label] of [
    ["from", "发表自"],
    ["to", "发表至"],
    ["seen_from", "发现自"],
    ["seen_to", "发现至"],
  ] as const) {
    if (filter[key])
      chips.push({
        label: label + " " + filter[key],
        remove: () => change({ ...filter, [key]: "" }),
      });
  }
  return (
    <>
      <a className="skip" href="#workspace">
        跳到工作台
      </a>
      <header>
        <a className="brand" href="#" aria-label="Glean 首页">
          <i aria-hidden="true">▤</i>Glean
        </a>
        {topics.data && (
          <label className="topic-switch">
            <span>研究主题</span>
            <select value={topicSlug} onChange={(e) => openTopic(e.target.value)}
              ref={(node) => {
                if (node && sessionStorage.getItem("glean.focusTopic") === topicSlug) {
                  node.focus({preventScroll:true});
                  sessionStorage.removeItem("glean.focusTopic");
                }
              }}>
              {!topics.data.some((t) => t.slug === topicSlug) && <option value={topicSlug}>选择主题</option>}
              {topics.data.map((t) => <option key={t.slug} value={t.slug}>{t.name}</option>)}
            </select>
          </label>
        )}
        {topics.isError && <button onClick={() => void topics.refetch()}>重新读取主题列表</button>}
        <nav aria-label="主导航">
          <a className={home || paper ? "active" : ""} href="#">
            论文工作台
          </a>
          <a className={coverage ? "active" : ""} href="#coverage">
            采集覆盖
          </a>
          {user?.role === "maintainer" && (
            <a className={refs ? "active" : ""} href="#references">
              参照查漏
            </a>
          )}
        </nav>
        <div className="session">
          {user ? (
            <>
              <span>{user.name}</span>
              <button
                onClick={async () => {
                  try {
                    await api("logout", {});
                    owner.current = "";
                    setUser(null);
                    setMerge(false);
                    if (refs) location.hash = "";
                  } catch (e) {
                    msg((e as Error).message);
                  }
                }}
              >
                退出
              </button>
            </>
          ) : (
            <button onClick={() => setLogin(true)}>登录</button>
          )}
        </div>
      </header>
      {notice && (
        <div role="status" className="message">
          {notice}{" "}
          <button className="text" onClick={() => msg("")}>
            关闭
          </button>
        </div>
      )}
      {!topic && (
        <p className="wide" role="status">
          {topicError || "正在载入主题…"}{" "}
          <button onClick={refreshTopic}>重新加载</button>
        </p>
      )}
      {topic && (
        <>
          <main id="workspace" hidden={!home} className="workspace">
            <div className="mast">
              <div>
                <h1>{topic.name}</h1>
                <p>自 {topic.from} 起追踪</p>
              </div>
              <div className="actions">
                <button onClick={() => saveDialog(true)}>保存当前视图</button>
                <select
                  aria-label="打开已保存的视图"
                  value=""
                  onChange={(e) => {
                    const v = views.find(
                      (x) => x.name === e.target.value,
                    );
                    if (v) {
                      change(v.filters);
                      setQueryText(v.filters.q);
                      void queryClient.invalidateQueries({
                        queryKey: ["papers", topicSlug, user?.id || "", v.filters],
                      });
                    }
                  }}
                >
                  <option value="">本主题的视图（{views.length}）</option>
                  {views.map((v) => (
                    <option key={v.name}>{v.name}</option>
                  ))}
                </select>
              </div>
            </div>
            {home && <CoverageSummary />}
            <div className="workgrid">
              <aside className="desktop">
                <div className="sectionhead">
                  <h2>筛选条件</h2>
                  <button
                    className="text"
                    onClick={() => change({ sort: filter.sort })}
                  >
                    清空
                  </button>
                </div>
                {facetPanel}
              </aside>
              <section aria-label="论文列表" className="catalog">
                <div className="tabs" aria-label="排列方式">
                  {Object.entries(sortNames).map(([k, v]) => (
                    <button
                      key={k}
                      aria-pressed={(filter.sort || "published") === k}
                      onClick={() =>
                        change({
                          ...filter,
                          sort: k,
                          since:
                            k === "discovery"
                              ? lastVisit || undefined
                              : undefined,
                        })
                      }
                    >
                      {v}
                    </button>
                  ))}
                </div>
                <div className="tools">
                  <input
                    className="search"
                    type="search"
                    aria-label="检索论文"
                    placeholder="检索题名、作者、关键词或标识符"
                    value={filter.q || ""}
                    onChange={(e) => change({ ...filter, q: e.target.value }, true)}
                    onBlur={() => { typing.current = false; }}
                  />
                  <select
                    aria-label="列表范围"
                    value={filter.preset || "effective"}
                    onChange={(e) =>
                      change({ ...filter, preset: e.target.value })
                    }
                  >
                    <option value="effective">有效发现</option>
                    <option value="selected">精选纳入</option>
                    <option value="cards">待人工裁决</option>
                    <option value="all">全部走查</option>
                  </select>
                  <button
                    className="mobile-filter"
                    onClick={() => setDrawer(true)}
                  >
                    筛选
                  </button>
                </div>
                {filter.sort === "discovery" && (
                  <label className="since">
                    首次发现自
                    <input
                      type="date"
                      value={filter.seen_from || ""}
                      onChange={(e) =>
                        change({ ...filter, seen_from: e.target.value })
                      }
                    />
                  </label>
                )}
                {!!chips.length && (
                  <div className="chips">
                    {chips.map((c, i) => (
                      <button key={i} onClick={c.remove}>
                        {c.label} ×
                      </button>
                    ))}
                  </div>
                )}
                <div className="count" aria-live="polite" ref={resultCount} tabIndex={-1}>
                  {session.isError ? "无法读取登录状态" : loading
                    ? "正在检索…"
                    : result.total.toLocaleString() + " 篇论文"}
                </div>
                {session.isError ? (
                  <p role="alert">{session.error.message} <button onClick={() => void session.refetch()}>重新读取</button></p>
                ) : search.error ? (
                  <p role="alert">
                    {search.error.message}{" "}
                    <button onClick={() => void search.refetch()}>重试</button>
                  </p>
                ) : !loading && !result.total ? (
                  <div className="empty">
                    <h2>未找到符合条件的论文</h2>
                    <p>
                      {chips.length || filter.q
                        ? "可以移除筛选条件，或更换检索词。"
                        : "可在采集覆盖中查看已安排的范围与进度。"}
                    </p>
                    {history.length > 0 && <button className="primary" onClick={undoFilter}>退回上一步</button>}
                    <button
                      onClick={() =>
                        change({ sort: "published", preset: "all" })
                      }
                    >
                      查看全部走查
                    </button>
                  </div>
                ) : null}
                {papers.map((p) => (
                  <article className="paper-row" key={p.id}>
                    <div className="meta">
                      <b>{p.venue || "载体待核"}</b>
                      {p.track !== "待核" && <span>{p.track}</span>}
                      <span>
                        {filter.sort === "discovery"
                          ? "发现于 " + date(p.first_seen_at)
                          : filter.sort === "changes"
                            ? "变化于 " + date(p.changed_at)
                            : date(p.published)}
                      </span>
                    </div>
                    <h2>
                      <a
                        id={"paper-" + p.id}
                        href={"#paper/" + p.id}
                        onClick={() => {
                          place.current = {
                            y: window.scrollY,
                            anchor: "paper-" + p.id,
                            route: location.hash,
                          };
                        }}
                      >
                        {p.title || "题名待核"}
                      </a>
                    </h2>
                    {p.title_zh && <p>{p.title_zh}</p>}
                    <div className="metadata">
                      <span>{p.status}</span> · {p.sources.join(" / ")}
                      {p.conflict ? " · 跨源信息待核" : ""}
                    </div>
                    <div className="classification">
                      {p.publication_status !== "待核" && <span>{p.publication_status}</span>}
                      {p.paper_type !== "待核" && <span>{p.paper_type}</span>}
                      {topic.schema.dimensions.map((d) => {
                        const prefix = d.key + ":";
                        const values = p.facet_tags.filter((v) => v.startsWith(prefix)).map((v) => v.slice(prefix.length));
                        return values.length > 0 && <span key={d.key}>{d.label} · {values.join("、")}</span>;
                      })}
                    </div>
                  </article>
                ))}
                {search.hasNextPage && (
                  <button
                    className="loadmore"
                    disabled={loading || search.isFetching}
                    onClick={() => void search.fetchNextPage()}
                  >
                    继续加载
                  </button>
                )}
              </section>
            </div>
          </main>
          {paper && (
            <Paper
              key={paper}
              id={paper}
              back={back}
              topic={topic}
              user={user}
              personal={personal}
              save={record}
              changed={() =>
                void queryClient.invalidateQueries({ queryKey: ["papers"] })
              }
            />
          )}
          {coverage && (
            <Coverage key={route} user={user} topic={topic} reconfigure={refreshTopic} interrupted={interrupted} />
          )}
          {refs &&
            (user?.role === "maintainer" ? (
              <References filters={filter} topic={topic} />
            ) : (
              <main className="wide">
                <h1>参照书目查漏</h1>
                <p>使用维护者账号登录后可核对参照书目。</p>
              </main>
            ))}
        </>
      )}
      {login && (
        <Login
          close={() => setLogin(false)}
          success={(u) => {
            setLogin(false);
            setUser(u);
          }}
        />
      )}
      {drawer && (
        <Modal title="筛选条件" close={() => setDrawer(false)}>
          {facetPanel}
          <button className="primary" onClick={() => setDrawer(false)}>
            查看 {result.total} 篇论文
          </button>
        </Modal>
      )}
      {saveView && (
        <Modal title="保存当前视图" close={() => saveDialog(false)}>
          <form
            onSubmit={async (e) => {
              e.preventDefault();
              const name = String(
                new FormData(e.currentTarget).get("name"),
              ).trim();
              if (!name) return;
              setSaving(true);
              try {
                await persist({
                  papers: [],
                  views: [
                    {
                      name,
                      topic:topicSlug,
                      filters: filter,
                      updated: new Date().toISOString(),
                    },
                  ],
                });
                saveDialog(false);
                msg("视图已保存");
              } catch (e) {
                msg((e as Error).message);
              } finally {
                setSaving(false);
              }
            }}
          >
            <label>
              视图名称
              <input name="name" autoFocus required maxLength={100} />
            </label>
            <p>视图保存在「{topic?.name}」，再次打开时会显示新采到的匹配论文。</p>
            <button disabled={saving} className="primary">
              保存视图
            </button>
          </form>
        </Modal>
      )}
      {merge && user && (
        <Modal
          title="合并本机阅读记录"
          close={() => {
            sessionStorage.setItem("glean.dismiss." + user.id, "1");
            setMerge(false);
          }}
        >
          <p>
            本机有 {guest.papers.length} 篇阅读记录、{guest.views.length}{" "}
            个视图。同一条记录保留最近保存的版本。
          </p>
          {mergeError && <p role="alert">{mergeError}</p>}
          <button className="primary" disabled={saving} onClick={mergeLocal}>
            合并到账号
          </button>
          <button
            onClick={() => {
              sessionStorage.setItem("glean.dismiss." + user.id, "1");
              setMerge(false);
            }}
          >
            稍后处理
          </button>
        </Modal>
      )}
    </>
  );
}
createRoot(document.getElementById("root")!).render(
  <QueryClientProvider client={queryClient}>
    <App />
  </QueryClientProvider>,
);
