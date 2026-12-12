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

  function tickClocks() {
    const now = Date.now();
    document.querySelectorAll("time[data-clock]").forEach((el) => {
      const ts = Date.parse(el.dateTime);
      if (!Number.isFinite(ts)) return;
      el.textContent = formatRelative(now - ts);
    });
  }

  function applyActiveTab() {
    const dashboard = document.getElementById("dashboard");
    if (!dashboard) return;
    const tabs = dashboard.querySelectorAll('[role="tablist"] [role="tab"]');
    tabs.forEach((tab) => {
      const active = tab.dataset.tab === state.activeTab;
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
      const panelId = tab.getAttribute("aria-controls");
      if (panelId) {
        const panel = document.getElementById(panelId);
        if (panel) panel.hidden = !active;
      }
    });
  }

  function restoreOpenGroups() {
    document.querySelectorAll("details[data-group-key]").forEach((details) => {
      const key = details.dataset.groupKey;
      details.open = Boolean(key && state.openGroups.has(key));
    });
  }

  function syncControlUI() {
    const depBar = document.querySelector('[data-filter-bar="provider"]');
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

    const authorBar = document.querySelector('[data-filter-bar="author"]');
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
      const statusBar = document.querySelector(`[data-status-bar="${panel}"]`);
      if (statusBar) {
        statusBar.querySelectorAll("[data-status-value]").forEach((btn) => {
          btn.setAttribute(
            "aria-pressed",
            String(btn.dataset.statusValue === state.filters[panel].status),
          );
        });
      }
      const searchInput = document.querySelector(`[data-search="${panel}"]`);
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

  function filterDependabot() {
    const list = document.querySelector('[data-group-list="dependabot"]');
    const countEl = document.querySelector('[data-visible-count="dependabot"]');
    const emptyEl = document.querySelector('[data-filter-empty="dependabot"]');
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
  }

  function filterTrusted() {
    const list = document.querySelector('[data-group-list="trusted"]');
    const countEl = document.querySelector('[data-visible-count="trusted"]');
    const emptyEl = document.querySelector('[data-filter-empty="trusted"]');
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
  }

  function filterThirdParty() {
    const tbody = document.querySelector('[data-pr-table="third-party"]');
    const panel = document.querySelector("[data-third-party-panel]");
    const countEl = document.querySelector('[data-visible-count="third-party"]');
    const emptyEl = document.querySelector('[data-filter-empty="third-party"]');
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
  }

  function applyAllFilters() {
    syncControlUI();
    filterDependabot();
    filterTrusted();
    filterThirdParty();
  }

  function swapDashboard(html) {
    const activeEl = document.activeElement;
    let restoreFocus = null;
    if (activeEl && activeEl.dataset && activeEl.dataset.search) {
      restoreFocus = {
        panel: activeEl.dataset.search,
        start: activeEl.selectionStart,
        end: activeEl.selectionEnd,
      };
    }

    if (window.htmx && typeof window.htmx.swap === "function") {
      window.htmx.swap("#dashboard", html, { swapStyle: "outerHTML", settleDelay: 0 });
    } else {
      const target = document.getElementById("dashboard");
      if (target) {
        const template = document.createElement("template");
        template.innerHTML = html.trim();
        if (template.content.firstElementChild) {
          target.replaceWith(template.content.firstElementChild);
        }
      }
    }

    const updated = document.getElementById("dashboard");
    if (window.uvyEnhance && updated) {
      window.uvyEnhance(updated);
    }

    applyActiveTab();
    restoreOpenGroups();
    applyAllFilters();
    tickClocks();

    if (restoreFocus) {
      const input = document.querySelector(`[data-search="${restoreFocus.panel}"]`);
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

  window.addEventListener("hashchange", () => {
    state.activeTab = initialTab();
    applyActiveTab();
  });

  applyActiveTab();
  applyAllFilters();
  tickClocks();
  setInterval(tickClocks, 15000);
  connect();
})();
