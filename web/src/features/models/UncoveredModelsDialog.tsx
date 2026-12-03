import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Input } from "@heroui/react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { Button, Dialog, Empty } from "../../components/ui";
import { useI18n } from "../../i18n";
import { useSession } from "../../session";

// 同名模型只占一行，每个渠道链接保留自己的模型筛选条件。
export function UncoveredModelsDialog({
  channels,
  onClose,
}: {
  channels: { id: number; name: string }[];
  onClose: () => void;
}) {
  const { client } = useSession();
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const missing = useQuery({
    queryKey: ["missing-models"],
    queryFn: ({ signal }) => api(client!).missingModels(signal),
    staleTime: 0,
  });
  const names = new Map(channels.map((c) => [c.id, c.name]));
  const groups = new Map<string, { id: number; name: string }[]>();
  for (const item of missing.data?.items ?? []) {
    const group = groups.get(item.model) ?? [];
    group.push({
      id: item.channel_id,
      name: item.channel_name || names.get(item.channel_id) || t("common.unnamedChannel"),
    });
    groups.set(item.model, group);
  }
  const needle = search.trim().toLowerCase();
  const visible = [...groups]
    .sort(([a], [b]) => a.localeCompare(b))
    .filter(
      ([model, sources]) =>
        model.toLowerCase().includes(needle) ||
        sources.some((s) => s.name.toLowerCase().includes(needle)),
    );
  return (
    <Dialog title={t("modelsPage.uncovered.title")} onClose={onClose}>
      {missing.isError ? (
        <div className="inline-error" role="alert">
          {String(missing.error)}{" "}
          <Button variant="secondary" onClick={() => void missing.refetch()}>
            {t("common.retry")}
          </Button>
        </div>
      ) : missing.isPending ? (
        <Empty>{t("common.loading")}</Empty>
      ) : !groups.size ? (
        <Empty>{t("modelsPage.uncovered.empty")}</Empty>
      ) : (
        <>
          <p className="muted">
            {t("modelsPage.uncovered.summary", {
              models: groups.size,
              entries: missing.data.items.length,
            })}
          </p>
          <Input
            aria-label={t("modelChanges.search")}
            placeholder={t("modelChanges.search")}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
          {visible.length ? (
            <dl className="uncovered-models-list">
              {visible.map(([model, sources]) => (
                <div key={model}>
                  <dt className="mono">{model}</dt>
                  <dd>
                    {sources.map(({ id, name }) => (
                      <Link
                        key={id}
                        to={`/models/channel/${id}?model=${encodeURIComponent(model)}`}
                      >
                        {name}
                      </Link>
                    ))}
                  </dd>
                </div>
              ))}
            </dl>
          ) : (
            <Empty>{t("modelsPage.uncovered.noMatch")}</Empty>
          )}
        </>
      )}
    </Dialog>
  );
}
