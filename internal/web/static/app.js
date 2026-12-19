(function () {
  if (window.htmx && window.htmx.config) {
    window.htmx.config.allowEval = false;
    window.htmx.config.allowScriptTags = false;
  }

  const VALID_TABS = new Set(["dependabot", "trusted", "third-party"]);
  const connectionEl = document.getElementById("connection-status");

  const state = {
    activeTab: initialTab(),
    openGroups: new Set(),
    filters: {
      dependabot: { provider: "", status: "", query: "" },
      trusted: { author: "", status: "", query: "" },
      "third-party": { status: "", query: "" },
    },
  };

  let eventSource = null;
  let lastHTML = null;

  function initialTab() {
    const hash = (window.location.hash || "").replace(/^#/, "");
    return VALID_TABS.has(hash) ? hash : "dependabot";
  }

  function setConnectionStatus(label, kind) {
    if (!connectionEl) return;
    connectionEl.textContent = label;
    connectionEl.dataset.state = kind;
    connectionEl.classList.remove("uvy-status--ok", "uvy-status--warn", "uvy-status--danger");
    if (kind === "live") {
      connectionEl.classList.add("uvy-status--ok");
    } else if (kind === "connecting") {
      connectionEl.classList.add("uvy-status--warn");
    } else {
      connectionEl.classList.add("uvy-status--danger");
    }
  }

  function formatRelative(ms) {
    const seconds = Math.max(0, Math.floor(ms / 1000));
    if (seconds < 60) return "just now";
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${minutes}m ago`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${hours}h ago`;
    const days = Math.floor(hours / 24);
    return `${days}d ago`;
  }

  function tickClocks(root = document) {
    if (!root) return;
    const now = Date.now();
    root.querySelectorAll("time[data-clock]").forEach((el) => {
      const ts = Date.parse(el.dateTime);
      if (!Number.isFinite(ts)) return;
      el.textContent = formatRelative(now - ts);
    });
  }

  function applyActiveTab(root = document) {
    if (!root) return;
    const dashboard =
      root.id === "dashboard" ? root : root.querySelector("#dashboard");
    if (!dashboard) return;
    const tabs = dashboard.querySelectorAll('[role="tablist"] [role="tab"]');
    tabs.forEach((tab) => {
      const active = tab.dataset.tab === state.activeTab;
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
      const panelId = tab.getAttribute("aria-controls");
      if (panelId) {
        const panel = dashboard.querySelector(`[id="${panelId}"]`);
        if (panel) panel.hidden = !active;
      }
    });
  }

  function restoreOpenGroups(root = document) {
    if (!root) return;
    root.querySelectorAll("details[data-group-key]").forEach((details) => {
      const key = details.dataset.groupKey;
      details.open = Boolean(key && state.openGroups.has(key));
    });
  }

  function syncControlUI(root = document) {
    if (!root) return;
    const depBar = root.querySelector('[data-filter-bar="provider"]');
    if (depBar) {
      const hasMatch = [...depBar.querySelectorAll("[data-filter-value]")].some(
        (btn) => btn.dataset.filterValue === state.filters.dependabot.provider,
      );
      if (!hasMatch) state.filters.dependabot.provider = "";
      depBar.querySelectorAll("[data-filter-value]").forEach((btn) => {
        btn.setAttribute(
          "aria-pressed",
          String(btn.dataset.filterValue === state.filters.dependabot.provider),
        );
      });
    }

    const authorBar = root.querySelector('[data-filter-bar="author"]');
    if (authorBar) {
      const hasMatch = [...authorBar.querySelectorAll("[data-filter-value]")].some(
        (btn) => btn.dataset.filterValue === state.filters.trusted.author,
      );
      if (!hasMatch) state.filters.trusted.author = "";
      authorBar.querySelectorAll("[data-filter-value]").forEach((btn) => {
        btn.setAttribute(
          "aria-pressed",
          String(btn.dataset.filterValue === state.filters.trusted.author),
        );
      });
    } else {
      state.filters.trusted.author = "";
    }

    ["dependabot", "trusted", "third-party"].forEach((panel) => {
      const statusBar = root.querySelector(`[data-status-bar="${panel}"]`);
      if (statusBar) {
        statusBar.querySelectorAll("[data-status-value]").forEach((btn) => {
          btn.setAttribute(
            "aria-pressed",
            String(btn.dataset.statusValue === state.filters[panel].status),
          );
        });
      }
      const searchInput = root.querySelector(`[data-search="${panel}"]`);
      if (searchInput && searchInput.value !== state.filters[panel].query) {
        searchInput.value = state.filters[panel].query;
      }
    });
  }

  function matchesStatus(group, status) {
    if (!status) return true;
    if (status === "passing") return group.dataset.hasPassing === "true";
    if (status === "failing") return group.dataset.hasFailing === "true";
    if (status === "pending") return group.dataset.hasPending === "true";
    return true;
  }

  function filterDependabot(root = document) {
    if (!root) return;
    const list = root.querySelector('[data-group-list="dependabot"]');
    const countEl = root.querySelector('[data-visible-count="dependabot"]');
    const emptyEl = root.querySelector('[data-filter-empty="dependabot"]');
    if (!list) return;

    const { provider, status, query } = state.filters.dependabot;
    const q = query.trim().toLowerCase();
    let visibleGroups = 0;

    list.querySelectorAll("details[data-group-key]").forEach((group) => {
      const providerOk = !provider || group.dataset.provider === provider;
      const statusOk = matchesStatus(group, status);
      const searchText = group.dataset.searchText || "";
      const queryOk = !q || searchText.includes(q);
      const show = providerOk && statusOk && queryOk;

      group.hidden = !show;
      if (show) {
        visibleGroups++;
        group.querySelectorAll("tr[data-pr-row]").forEach((row) => {
          const rowStatusOk = !status || row.dataset.checkState === status;
          row.hidden = !rowStatusOk;
        });
      }
    });

    if (countEl) {
      countEl.textContent = `${visibleGroups} ${visibleGroups === 1 ? "group" : "groups"}`;
    }
    if (emptyEl) {
      emptyEl.hidden = visibleGroups > 0;
    }
    const copyBtn = root.querySelector('[data-copy-visible="dependabot"]');
    if (copyBtn) {
      copyBtn.disabled = visibleGroups === 0;
    }
  }

  function filterTrusted(root = document) {
    if (!root) return;
    const list = root.querySelector('[data-group-list="trusted"]');
    const countEl = root.querySelector('[data-visible-count="trusted"]');
    const emptyEl = root.querySelector('[data-filter-empty="trusted"]');
    if (!list) return;

    const { author, status, query } = state.filters.trusted;
    const q = query.trim().toLowerCase();
    let visibleGroups = 0;

    list.querySelectorAll("details[data-group-key]").forEach((group) => {
      const authors = (group.dataset.authors || "").split(",").filter(Boolean);
      const authorOk = !author || authors.includes(author);
      const statusOk = matchesStatus(group, status);
      const searchText = group.dataset.searchText || "";
      const queryOk = !q || searchText.includes(q);
      const show = authorOk && statusOk && queryOk;

      group.hidden = !show;
      if (show) {
        visibleGroups++;
        group.querySelectorAll("tr[data-pr-row]").forEach((row) => {
          const rowAuthorOk = !author || row.dataset.author === author;
          const rowStatusOk = !status || row.dataset.checkState === status;
          row.hidden = !(rowAuthorOk && rowStatusOk);
        });
      }
    });

    if (countEl) {
      countEl.textContent = `${visibleGroups} ${visibleGroups === 1 ? "branch" : "branches"}`;
    }
    if (emptyEl) {
      emptyEl.hidden = visibleGroups > 0;
    }
    const copyBtn = root.querySelector('[data-copy-visible="trusted"]');
    if (copyBtn) {
      copyBtn.disabled = visibleGroups === 0;
    }
  }

  function filterThirdParty(root = document) {
    if (!root) return;
    const tbody = root.querySelector('[data-pr-table="third-party"]');
    const panel = root.querySelector("[data-third-party-panel]");
    const countEl = root.querySelector('[data-visible-count="third-party"]');
    const emptyEl = root.querySelector('[data-filter-empty="third-party"]');
    if (!tbody) return;

    const { status, query } = state.filters["third-party"];
    const q = query.trim().toLowerCase();
    let visibleRows = 0;

    tbody.querySelectorAll("tr[data-pr-row]").forEach((row) => {
      const statusOk = !status || row.dataset.checkState === status;
      const searchText = row.dataset.searchText || "";
      const queryOk = !q || searchText.includes(q);
      const show = statusOk && queryOk;
      row.hidden = !show;
      if (show) visibleRows++;
    });

    if (panel) panel.hidden = visibleRows === 0;
    if (countEl) {
      countEl.textContent = `${visibleRows} ${visibleRows === 1 ? "PR" : "PRs"}`;
    }
    if (emptyEl) {
      emptyEl.hidden = visibleRows > 0;
    }
    const copyBtn = root.querySelector('[data-copy-visible="third-party"]');
    if (copyBtn) {
      copyBtn.disabled = visibleRows === 0;
    }
  }

  function formatPRLine(row, opts) {
    const repo = row.dataset.repo || "";
    const num = row.dataset.prNumber || "";
    const ref = repo && num ? `${repo}#${num}` : repo || (num ? `#${num}` : "");
    const parts = [ref];

    if (opts.includeAuthor && row.dataset.authorDisplay) {
      let author = `@${row.dataset.authorDisplay}`;
      if (row.dataset.coauthor) {
        author += ` (${row.dataset.coauthor})`;
      } else if (row.dataset.isBot === "true") {
        author += " (bot)";
      }
      parts.push(author);
    }

    const headRef = row.dataset.headRef || "";
    if (headRef && (opts.includeBranch || headRef !== opts.groupBranch)) {
      parts.push(`branch: ${headRef}`);
    }

    if (row.dataset.nonDefaultBase === "true" && row.dataset.baseRef) {
      parts.push(`base: ${row.dataset.baseRef}`);
    }

    const checkSummary = row.dataset.checkSummary || row.dataset.checkState || "";
    if (checkSummary) {
      parts.push(`checks: ${checkSummary}`);
    }

    const reviewLabel = row.dataset.reviewLabel || "";
    if (reviewLabel && reviewLabel !== "No reviews") {
      parts.push(`review: ${reviewLabel}`);
    }

    if (row.dataset.draft === "true") {
      parts.push("draft");
    }

    if (row.dataset.prTitle) {
      parts.push(row.dataset.prTitle);
    }

    if (row.dataset.prUrl) {
      parts.push(row.dataset.prUrl);
    }

    return `- ${parts.filter(Boolean).join(" | ")}`;
  }

  function activeFilterSummary(panel) {
    const f = state.filters[panel];
    if (!f) return "";
    const parts = [];
    if (panel === "dependabot" && f.provider) {
      const pill = [
        ...document.querySelectorAll('[data-filter-bar="provider"] [data-filter-value]'),
      ].find((btn) => btn.dataset.filterValue === f.provider);
      let label = f.provider;
      if (pill) {
        const clone = pill.cloneNode(true);
        clone.querySelectorAll(".pill-count").forEach((el) => el.remove());
        const text = clone.textContent.trim();
        if (text) label = text;
      }
      parts.push(`ecosystem=${label}`);
    }
    if (panel === "trusted" && f.author) {
      parts.push(`author=@${f.author}`);
    }
    if (f.status) {
      parts.push(`status=${f.status}`);
    }
    if (f.query && f.query.trim()) {
      parts.push(`query="${f.query.trim()}"`);
    }
    return parts.join(", ");
  }

  function formatVisiblePRsText(panel) {
    const dashboard = document.getElementById("dashboard");
    const org = (dashboard && dashboard.dataset.org) || "";
    const orgSuffix = org ? ` (${org})` : "";
    const filterLine = activeFilterSummary(panel);

    if (panel === "dependabot") {
      const list = document.querySelector('[data-group-list="dependabot"]');
      if (!list) return "";
      const groups = [];
      let totalPRs = 0;

      list.querySelectorAll("details[data-group-key]").forEach((group) => {
        if (group.hidden) return;
        const rows = [...group.querySelectorAll("tr[data-pr-row]")].filter(
          (row) => !row.hidden,
        );
        if (rows.length === 0) return;
        totalPRs += rows.length;
        groups.push({ group, rows });
      });

      if (groups.length === 0) return "";

      const lines = [`# Dependabot Pull Requests${orgSuffix}`];
      if (filterLine) lines.push(`Filters: ${filterLine}`);
      lines.push(
        `Showing ${groups.length} ${groups.length === 1 ? "group" : "groups"} (${totalPRs} ${totalPRs === 1 ? "PR" : "PRs"})`,
      );

      groups.forEach(({ group, rows }) => {
        const providerLabel = group.dataset.providerLabel || "";
        const title = group.dataset.groupTitle || "";
        const branch = group.dataset.branch || "";
        const heading = providerLabel ? `[${providerLabel}] ${title}` : title;
        lines.push("");
        lines.push(
          `## ${heading} (${rows.length} ${rows.length === 1 ? "PR" : "PRs"})`,
        );
        if (branch) {
          lines.push(`Branch: ${branch}`);
        }
        rows.forEach((row) => {
          lines.push(
            formatPRLine(row, {
              includeAuthor: false,
              includeBranch: false,
              groupBranch: branch,
            }),
          );
        });
      });

      return lines.join("\n");
    }

    if (panel === "trusted") {
      const list = document.querySelector('[data-group-list="trusted"]');
      if (!list) return "";
      const groups = [];
      let totalPRs = 0;

      list.querySelectorAll("details[data-group-key]").forEach((group) => {
        if (group.hidden) return;
        const rows = [...group.querySelectorAll("tr[data-pr-row]")].filter(
          (row) => !row.hidden,
        );
        if (rows.length === 0) return;
        totalPRs += rows.length;
        groups.push({ group, rows });
      });

      if (groups.length === 0) return "";

      const lines = [`# Trusted Contributor Pull Requests${orgSuffix}`];
      if (filterLine) lines.push(`Filters: ${filterLine}`);
      lines.push(
        `Showing ${groups.length} ${groups.length === 1 ? "branch" : "branches"} (${totalPRs} ${totalPRs === 1 ? "PR" : "PRs"})`,
      );

      groups.forEach(({ group, rows }) => {
        const branch = group.dataset.branch || "";
        const authors = [
          ...new Set(
            rows.map((row) => row.dataset.authorDisplay).filter(Boolean),
          ),
        ];
        lines.push("");
        lines.push(
          `## ${branch} (${rows.length} ${rows.length === 1 ? "PR" : "PRs"})`,
        );
        if (branch) {
          lines.push(`Branch: ${branch}`);
        }
        if (authors.length > 0) {
          lines.push(`Authors: ${authors.map((a) => `@${a}`).join(", ")}`);
        }
        rows.forEach((row) => {
          lines.push(
            formatPRLine(row, {
              includeAuthor: true,
              includeBranch: false,
              groupBranch: branch,
            }),
          );
        });
      });

      return lines.join("\n");
    }

    if (panel === "third-party") {
      const tbody = document.querySelector('[data-pr-table="third-party"]');
      if (!tbody) return "";
      const rows = [...tbody.querySelectorAll("tr[data-pr-row]")].filter(
        (row) => !row.hidden,
      );
      if (rows.length === 0) return "";

      const lines = [`# 3rd Party Pull Requests${orgSuffix}`];
      if (filterLine) lines.push(`Filters: ${filterLine}`);
      lines.push(`Showing ${rows.length} ${rows.length === 1 ? "PR" : "PRs"}`);
      lines.push("");
      rows.forEach((row) => {
        lines.push(
          formatPRLine(row, {
            includeAuthor: true,
            includeBranch: true,
            groupBranch: "",
          }),
        );
      });

      return lines.join("\n");
    }

    return "";
  }

  async function copyVisiblePRs(button) {
    if (!button || button.disabled) return;
    const panel = button.dataset.copyVisible;
    const text = formatVisiblePRsText(panel);
    if (!text) return;

    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(text);
      } else {
        const area = document.createElement("textarea");
        area.value = text;
        area.setAttribute("readonly", "");
        area.className = "sr-only";
        document.body.append(area);
        area.select();
        document.execCommand("copy");
        area.remove();
      }
    } catch (_) {}

    button.classList.add("is-copied");
    const liveId = button.dataset.copyStatus;
    if (liveId) {
      const live = document.getElementById(liveId);
      if (live) live.textContent = "Copied visible pull requests to clipboard.";
    }
    clearTimeout(button._copyTimer);
    button._copyTimer = setTimeout(() => {
      button.classList.remove("is-copied");
    }, 1800);
  }

  function applyAllFilters(root = document) {
    syncControlUI(root);
    filterDependabot(root);
    filterTrusted(root);
    filterThirdParty(root);
  }

  function swapDashboard(html) {
    const target = document.getElementById("dashboard");
    if (!target) return;

    const activeEl = document.activeElement;
    let restoreFocus = null;
    if (activeEl && activeEl.dataset && activeEl.dataset.search) {
      restoreFocus = {
        panel: activeEl.dataset.search,
        start: activeEl.selectionStart,
        end: activeEl.selectionEnd,
      };
    }

    const tpl = document.createElement("template");
    tpl.innerHTML = html.trim();
    const next = tpl.content.firstElementChild;
    if (!next) return;

    applyActiveTab(next);
    restoreOpenGroups(next);
    applyAllFilters(next);
    tickClocks(next);

    target.replaceWith(next);

    if (restoreFocus) {
      const input = next.querySelector(`[data-search="${restoreFocus.panel}"]`);
      if (input) {
        input.focus({ preventScroll: true });
        if (typeof restoreFocus.start === "number" && typeof restoreFocus.end === "number") {
          try {
            input.setSelectionRange(restoreFocus.start, restoreFocus.end);
          } catch (_) {}
        }
      }
    }
  }

  function connect() {
    if (eventSource) eventSource.close();
    setConnectionStatus("Connecting", "connecting");

    const source = new EventSource("/events");
    eventSource = source;

    source.onerror = () => {
      if (eventSource === source) {
        setConnectionStatus("Reconnecting", "offline");
      }
    };

    source.addEventListener("unavailable", () => {
      if (eventSource === source) {
        setConnectionStatus("Data unavailable", "offline");
      }
    });

    source.addEventListener("dashboard", (event) => {
      if (eventSource !== source) return;
      let data;
      try {
        data = JSON.parse(event.data);
      } catch (_) {
        return;
      }
      if (typeof data.html === "string" && data.html !== lastHTML) {
        swapDashboard(data.html);
        lastHTML = data.html;
      } else {
        tickClocks();
      }
      setConnectionStatus("Live", "live");
    });
  }

  document.addEventListener("click", (event) => {
    const copyBtn = event.target.closest(".group-summary .uvy-copy");
    if (copyBtn) {
      // Prevent toggling the parent <details> while allowing uvy.js to handle clipboard copy.
      event.preventDefault();
      return;
    }

    const tab = event.target.closest('[role="tablist"] [role="tab"]');
    if (tab && tab.dataset.tab && VALID_TABS.has(tab.dataset.tab)) {
      state.activeTab = tab.dataset.tab;
      if (window.location.hash !== `#${state.activeTab}`) {
        history.replaceState(null, "", `#${state.activeTab}`);
      }
      applyActiveTab();
      return;
    }

    const filterPill = event.target.closest("[data-filter-bar] [data-filter-value]");
    if (filterPill) {
      const bar = filterPill.closest("[data-filter-bar]");
      if (bar.dataset.filterBar === "provider") {
        state.filters.dependabot.provider = filterPill.dataset.filterValue || "";
        applyAllFilters();
      } else if (bar.dataset.filterBar === "author") {
        state.filters.trusted.author = filterPill.dataset.filterValue || "";
        applyAllFilters();
      }
      return;
    }

    const statusPill = event.target.closest("[data-status-bar] [data-status-value]");
    if (statusPill) {
      const bar = statusPill.closest("[data-status-bar]");
      const panel = bar && bar.dataset.statusBar;
      if (panel && state.filters[panel]) {
        state.filters[panel].status = statusPill.dataset.statusValue || "";
        applyAllFilters();
      }
      return;
    }

    const expandBtn = event.target.closest("[data-expand-all]");
    if (expandBtn) {
      const panel = expandBtn.dataset.expandAll;
      const list = document.querySelector(`[data-group-list="${panel}"]`);
      if (list) {
        list.querySelectorAll("details[data-group-key]").forEach((details) => {
          if (!details.hidden) {
            details.open = true;
            state.openGroups.add(details.dataset.groupKey);
          }
        });
      }
      return;
    }

    const copyVisibleBtn = event.target.closest("[data-copy-visible]");
    if (copyVisibleBtn) {
      copyVisiblePRs(copyVisibleBtn);
      return;
    }

    const collapseBtn = event.target.closest("[data-collapse-all]");
    if (collapseBtn) {
      const panel = collapseBtn.dataset.collapseAll;
      const list = document.querySelector(`[data-group-list="${panel}"]`);
      if (list) {
        list.querySelectorAll("details[data-group-key]").forEach((details) => {
          details.open = false;
          state.openGroups.delete(details.dataset.groupKey);
        });
      }
    }
  });

  document.addEventListener("input", (event) => {
    const search = event.target.closest("[data-search]");
    if (!search) return;
    const panel = search.dataset.search;
    if (panel && state.filters[panel]) {
      state.filters[panel].query = search.value;
      applyAllFilters();
    }
  });

  document.addEventListener(
    "toggle",
    (event) => {
      const details = event.target;
      if (!details || details.tagName !== "DETAILS" || !details.dataset.groupKey) return;
      if (details.open) {
        state.openGroups.add(details.dataset.groupKey);
      } else {
        state.openGroups.delete(details.dataset.groupKey);
      }
    },
    true,
  );

  document.addEventListener("focusin", (event) => {
    const tab = event.target.closest('[role="tablist"] [role="tab"]');
    if (
      tab &&
      tab.getAttribute("aria-selected") === "true" &&
      tab.dataset.tab &&
      VALID_TABS.has(tab.dataset.tab) &&
      state.activeTab !== tab.dataset.tab
    ) {
      state.activeTab = tab.dataset.tab;
      if (window.location.hash !== `#${state.activeTab}`) {
        history.replaceState(null, "", `#${state.activeTab}`);
      }
    }
  });

  window.addEventListener("hashchange", () => {
    state.activeTab = initialTab();
    applyActiveTab(document);
  });

  document.addEventListener("DOMContentLoaded", () => {
    applyActiveTab(document);
  });

  applyActiveTab(document);
  applyAllFilters(document);
  tickClocks(document);
  setInterval(() => tickClocks(document), 15000);
  connect();
})();
