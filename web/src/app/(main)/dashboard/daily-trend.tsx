// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";

export default function DailyTrend({
  dailyTokenData,
  dailyTrendConfig,
  fmtTokens,
}: {
  dailyTokenData: { date: string; input: number; output: number; cacheRead: number }[];
  dailyTrendConfig: ChartConfig;
  fmtTokens: (count: number) => string;
}) {
  return (
    <ChartContainer config={dailyTrendConfig} className="h-[200px] w-full">
      <BarChart data={dailyTokenData} margin={{ top: 4, right: 4, bottom: 0, left: 0 }} maxBarSize={40}>
        <CartesianGrid vertical={false} />
        <XAxis
          dataKey="date"
          tickLine={false}
          axisLine={false}
          tick={{ fontSize: 12 }}
          tickMargin={6}
          interval="preserveStartEnd"
        />
        <YAxis
          tickFormatter={(value) => fmtTokens(Number(value))}
          tickLine={false}
          axisLine={false}
          tick={{ fontSize: 12 }}
          width={44}
        />
        <ChartTooltip
          cursor={false}
          content={
            <ChartTooltipContent
              indicator="line"
              formatter={(value, name) => (
                <div className="flex w-full items-center justify-between gap-4">
                  <span>
                    {(dailyTrendConfig as Record<string, { label: string }>)[String(name)]?.label ?? String(name)}
                  </span>
                  <span className="font-mono font-semibold tabular-nums">{fmtTokens(Number(value))}</span>
                </div>
              )}
            />
          }
        />
        <Bar dataKey="input" stackId="1" fill="var(--color-input)" radius={[0, 0, 0, 0]} isAnimationActive={false} />
        <Bar dataKey="output" stackId="1" fill="var(--color-output)" radius={[0, 0, 0, 0]} isAnimationActive={false} />
        <Bar
          dataKey="cacheRead"
          stackId="1"
          fill="var(--color-cacheRead)"
          radius={[4, 4, 0, 0]}
          isAnimationActive={false}
        />
      </BarChart>
    </ChartContainer>
  );
}
