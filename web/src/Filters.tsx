import { useState } from "react";
import * as Popover from "@radix-ui/react-popover";
import {
  type Filter,
  type Topic,
  type Result,
  type Personal,
  readings,
} from "./data";
type Props = {
  value: Filter;
  change: (f: Filter) => void;
  topic: Topic;
  counts: Result["counts"];
  personal: Personal;
  venues: string[];
};
type Facet = {
  key: string;
  label: string;
  help: string;
  groups: { label: string; options: string[] }[];
};
export function Filters({
  value,
  change,
  topic,
  counts,
  personal,
  venues,
}: Props) {
  const [term, search] = useState<Record<string, string>>({});
  const group = (
    key: string,
    label: string,
    help: string,
    options: string[],
  ): Facet => ({
    key,
    label,
    help,
    groups: [
      {
        label: "",
        options: [
          ...new Set([
            ...options,
            ...Object.keys(counts[key] || {}),
            ...(value.include?.[key] || []),
            ...(value.exclude?.[key] || []),
          ]),
        ],
      },
    ],
  });
  const publicGroups = [
    group("status", "收录状态", "论文与主题、发表门槛的关系。", topic.statuses),
    group("publication", "发表状态", "区分预印本、正式发表和仅录用条目。", [
      "正式见刊",
      "在线发表",
      "已录用未出版",
      "预印本",
      "待核",
    ]),
    group("scope", "载体范围", "依据已登记的 CCF 或 JIF 及具体分轨。", [
      "会议 · CCF A",
      "会议 · CCF B",
      "会议 · CCF C",
      "期刊 · JIF > 10",
      "期刊 · JIF 4–10",
      "期刊 · JIF < 4",
      "特殊轨道或指标待核",
    ]),
    group("venue", "期刊与会议", "同组多个载体取并集。", [...venues, "待核"]),
    group("track", "分轨", "来自会议目录或出版方的分轨。", [
      "Findings",
      "待核",
    ]),
    group(
      "type",
      "论文类型",
      "依据判读结果区分方法、资源与综述等类型。",
      topic.types,
    ),
    group("depth", "核验深度", "最近一次判读使用的材料。", [
      "已核正文",
      "已读摘要",
      "仅题录",
    ]),
    group("source", "书目来源", "显示独立来源收录情况。", [
      "acl",
      "arxiv",
      "crossref",
      "dblp",
      "openalex",
      "openreview",
      "semanticscholar",
      "pubmed",
      "europepmc",
      "unpaywall",
    ]),
    group("evidence", "来源核对", "按收录来源数或同级来源的字段分歧筛选。", [
      "仅单源收录",
      "跨源信息待核",
    ]),
    group("reading", "个人阅读", "只影响自己的工作台。", readings),
    group(
      "tag",
      "个人标签",
      "自己保存的标签。",
      personal.papers.flatMap((x) => x.tags),
    ),
  ];
  const dimensions: Facet[] = topic.schema.dimensions.map((d) => ({
    key: d.key,
    label: d.label,
    help: d.description,
    groups: d.groups || [
      { label: "", options: (d.options || []).map((x) => x.value) },
    ],
  }));
  function mark(
    k: string,
    vs: string[],
    side: "include" | "exclude",
    on: boolean,
  ) {
    const other = side === "include" ? "exclude" : "include";
    const old = value[side]?.[k] || [];
    change({
      ...value,
      [side]: {
        ...value[side],
        [k]: on
          ? [...new Set([...old, ...vs])]
          : old.filter((x) => !vs.includes(x)),
      },
      [other]: {
        ...value[other],
        [k]: (value[other]?.[k] || []).filter((x) => !vs.includes(x)),
      },
    });
  }
  function facet(d: Facet) {
    const selected =
        (value.include?.[d.key]?.length || 0) +
        (value.exclude?.[d.key]?.length || 0),
      all = d.groups.flatMap((g) => g.options);
    return (
      <details key={d.key}>
        <summary>
          {d.label}
          {selected > 0 && <b>{selected}</b>}
        </summary>
        <div className="facet-body">
          <Popover.Root>
            <Popover.Trigger className="text" aria-label={d.label + "判别说明"}>
              ？ 判别说明
            </Popover.Trigger>
            <Popover.Content
              aria-label={d.label + "判别说明"}
              align="start"
              sideOffset={6}
              collisionPadding={12}
              className="z-10 max-w-64 rounded-md border border-solid border-[var(--line)] bg-white p-3 shadow-md"
            >
              <p>{d.help}</p>
              <Popover.Close className="text mt-1">关闭说明</Popover.Close>
            </Popover.Content>
          </Popover.Root>
          {all.length > 5 && (
            <input
              aria-label={"搜索" + d.label}
              placeholder="搜索选项"
              value={term[d.key] || ""}
              onChange={(e) => search({ ...term, [d.key]: e.target.value })}
            />
          )}
          <div className="actions">
            <button
              className="text"
              onClick={() => mark(d.key, all, "include", true)}
            >
              全选
            </button>
            <button
              className="text"
              onClick={() =>
                change({
                  ...value,
                  include: { ...value.include, [d.key]: [] },
                  exclude: { ...value.exclude, [d.key]: [] },
                })
              }
            >
              清空
            </button>
          </div>
          {d.groups.map((g) => (
            <div key={g.label}>
              {g.label && <h4>{g.label}</h4>}
              {g.options
                .filter((v) =>
                  v.toLowerCase().includes((term[d.key] || "").toLowerCase()),
                )
                .map((v) => {
                  const excluded = value.exclude?.[d.key]?.includes(v) || false;
                  return (
                    <div className="option" key={v}>
                      <label>
                        <input
                          type="checkbox"
                          checked={value.include?.[d.key]?.includes(v) || false}
                          onChange={(e) =>
                            mark(d.key, [v], "include", e.target.checked)
                          }
                        />
                        {v}
                      </label>
                      <small>{counts[d.key]?.[v] || 0}</small>
                      <button
                        aria-label={"排除" + v}
                        aria-pressed={excluded}
                        title={"排除" + v}
                        onClick={() => mark(d.key, [v], "exclude", !excluded)}
                      >
                        {excluded ? "已排" : "−"}
                      </button>
                    </div>
                  );
                })}
            </div>
          ))}
        </div>
      </details>
    );
  }
  return (
    <div className="facets">
      <h3>主题维度</h3>
      {dimensions.map(facet)}
      <h3>公共条件</h3>
      {publicGroups.map(facet)}
      <details>
        <summary>日期范围</summary>
        <div className="facet-body">
          {(
            [
              ["from", "发表起日"],
              ["to", "发表止日"],
              ["seen_from", "发现起日"],
              ["seen_to", "发现止日"],
            ] as const
          ).map(([k, label]) => (
            <label key={k}>
              {label}
              <input
                type="date"
                value={value[k] || ""}
                onChange={(e) => change({ ...value, [k]: e.target.value })}
              />
            </label>
          ))}
        </div>
      </details>
    </div>
  );
}
