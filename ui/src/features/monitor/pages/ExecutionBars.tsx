// 同一日期的总数、成功和失败柱均进入当日全部执行。图例仍可切换序列。
import { useEffect, useRef } from "react";
import * as echarts from "echarts/core";
import { BarChart } from "echarts/charts";
import { GridComponent, LegendComponent, TooltipComponent } from "echarts/components";
import { SVGRenderer } from "echarts/renderers";
import { tokens as t } from "@/design/tokens";
import { Link } from "react-router";
import { dayLink, type OverviewDay } from "@/lib/executions/overview";
import { msg } from "@/i18n";
import s from "../monitor.module.css";

echarts.use([BarChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer]);
const grid = { top: 36, left: 56, right: 16, bottom: 32 };
const K = msg.monitor.metrics;

export default function ExecutionBars({ env, days, canRead }: { env: string; days: OverviewDay[]; canRead: boolean }) {
  const node = useRef<HTMLDivElement>(null);
  const instance = useRef<echarts.EChartsType | null>(null);
  useEffect(() => {
    const chart = echarts.init(node.current!, undefined, { renderer: "svg" });
    instance.current = chart;
    const axisLabel = { color: t["color-text-tertiary"], fontSize: 12, fontFamily: t["font-family"] };
    chart.setOption({
      animation: false,
      grid,
      color: [t["chart-1"], t["color-success"], t["color-error"]],
      legend: { top: 0, left: 0, icon: "roundRect", itemWidth: 10, itemHeight: 10, itemGap: 20, textStyle: { ...axisLabel, color: t["color-text-secondary"] } },
      tooltip: { trigger: "axis", confine: true, renderMode: "richText", backgroundColor: t["color-bg-container"],
        borderColor: t["color-border"], textStyle: { color: t["color-text"], fontSize: 12 } },
      xAxis: { type: "category", data: days.map((d) => d.day), axisLine: { lineStyle: { color: t["chart-axis"] } },
        axisTick: { show: false }, axisLabel: { ...axisLabel, formatter: (day: string) => day.slice(5) } },
      yAxis: { type: "value", minInterval: 1, axisLabel: { ...axisLabel, formatter: `{value} ${K.unitCount}` },
        splitLine: { lineStyle: { color: t["chart-grid"] } } },
      series: [
        { name: K.chartTotal, data: days.map((d) => d.total) },
        { name: K.chartDone, data: days.map((d) => d.done ?? null) },
        { name: K.chartFailed, data: days.map((d) => d.failed ?? null) },
      ].map((series) => ({ ...series, type: "bar", barMaxWidth: 16 })),
    });
    const observer = new ResizeObserver(() => chart.resize());
    observer.observe(node.current!);
    return () => {
      observer.disconnect();
      instance.current = null;
      chart.dispose();
    };
  }, [days]);

  function highlight(index?: number) {
    const chart = instance.current;
    if (!chart) return;
    if (index === undefined) chart.dispatchAction({ type: "hideTip" });
    else chart.dispatchAction({ type: "showTip", x: chart.convertToPixel({ xAxisIndex: 0 }, index), y: grid.top + 1 });
  }

  return (
    <div className={s.bars}>
      <div ref={node} className={s.plot} role="img" aria-label={K.chartReleaseTitle} />
      {canRead && (
        <div className={s.dayLinks} style={grid}>
          {days.map((day, i) => day.total ? (
            <Link
              key={day.day}
              {...dayLink(env, day)}
              onMouseEnter={() => highlight(i)}
              onMouseLeave={() => highlight()}
              onFocus={() => highlight(i)}
              onBlur={() => highlight()}
            />
          ) : <span key={day.day} />)}
        </div>
      )}
    </div>
  );
}
