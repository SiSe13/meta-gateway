import { CheckboxControl } from "../components/ui";
import { useParams } from "react-router-dom";
import { useEffect, useState } from "react";
import { useModules } from "../hooks/useModules";
import { setPluginNavHidden, useHiddenPlugins } from "../lib/pluginNav";
import { useI18n } from "../i18n";
import { useSession } from "../session";

export function PluginHost() {
  const { id } = useParams<{ id: string }>();
  return id ? <PluginPage key={id} id={id} /> : null;
}

// 切换插件时重新申请专属票据，避免在新 iframe 中复用旧地址。
function PluginPage({ id }: { id: string }) {
  const { t } = useI18n();
  const { client } = useSession();
  const [error, setError] = useState(false);
  const [embedToken, setEmbedToken] = useState("");
  const modules = useModules();
  const hiddenPlugins = useHiddenPlugins();
  const pluginName =
    modules.modules.find((item) => item.id === id)?.name || t("common.unnamedPlugin");
  const navHidden = id ? hiddenPlugins.has(id) : false;

  useEffect(() => {
    if (!client) return;
    let live = true;
    client
      .request<{ token: string }>(`/admin/plugins/${encodeURIComponent(id)}/embed-token`, {
        method: "POST",
      })
      .then((result) => {
        if (live) setEmbedToken(result.token);
      })
      .catch(() => {
        if (live) setError(true);
      });
    return () => {
      live = false;
    };
  }, [id, client]);

  const src = embedToken
    ? `/admin/plugins/${encodeURIComponent(id)}/proxy/?t=${encodeURIComponent(embedToken)}`
    : "";

  return (
    <main className="page plugin-page">
      <div className="plugin-page-bar">
        <strong>{pluginName}</strong>
        <label className="plugin-nav-switch">
          <CheckboxControl
            checked={!navHidden}
            onChange={(event) => setPluginNavHidden(id, !event.target.checked)}
          />
          <span>{t("plugins.showInNav")}</span>
        </label>
      </div>
      <div className="plugin-host">
        {error ? (
          <p className="is-quiet" style={{ fontSize: 13 }}>
            {t("plugins.loadFailed")}
          </p>
        ) : src ? (
          <iframe
            title={t("plugins.title")}
            src={src}
            onError={() => setError(true)}
            referrerPolicy="no-referrer"
            className="plugin-host-frame"
            sandbox="allow-scripts allow-forms allow-modals allow-popups allow-pointer-lock"
          />
        ) : null}
      </div>
    </main>
  );
}
