<script>
    import "./scss/main.scss";

    import ThemeSwitcher from "@/components/base/ThemeSwitcher.svelte";
    import { _ } from "svelte-i18n";
    import Brand from "@/components/base/Brand.svelte";
    import LanguageSwitcher from "@/components/base/LanguageSwitcher.svelte";
    import Confirmation from "@/components/base/Confirmation.svelte";
    import TinyMCE from "@/components/base/TinyMCE.svelte";
    import Toasts from "@/components/base/Toasts.svelte";
    import Toggler from "@/components/base/Toggler.svelte";
    import { appName, hideControls, pageTitle } from "@/stores/app";
    import { resetConfirmation } from "@/stores/confirmation";
    import { setErrors } from "@/stores/errors";
    import { superuser } from "@/stores/superuser";
    import ApiClient from "@/utils/ApiClient";
    import CommonHelper from "@/utils/CommonHelper";
    import Router, { link, replace } from "svelte-spa-router";
    import active from "svelte-spa-router/active";
    import routes from "./routes";

    let oldLocation = undefined;

    const sections = [
        ["collections", "database-2", "common.menu.collection"],
        ["logs", "line-chart", "common.menu.log"],
        ["llm-documents", "book-open", "page.llm.title"],
        ["vectors", "stack", "page.vector.title"],
    ];

    let showAppSidebar = false;

    let isTinyMCEPreloaded = false;
    $: if ($superuser?.id) {
        loadSettings();
    }

    function handleRouteLoading(e) {
        if (e?.detail?.location === oldLocation) {
            return;
        }

        showAppSidebar = !!e?.detail?.userData?.showAppSidebar;

        oldLocation = e?.detail?.location;

        // resets
        $pageTitle = "";
        setErrors({});
        resetConfirmation();
    }

    function handleRouteFailure() {
        replace("/");
    }

    async function loadSettings() {
        if (!$superuser?.id) {
            return;
        }

        try {
            const settings = await ApiClient.settings.getAll({
                $cancelKey: "initialAppSettings",
            });
            $appName = settings?.meta?.appName || "";
            $hideControls = !!settings?.meta?.hideControls;

        } catch (err) {
            if (!err?.isAbort) {
                console.warn("Failed to load app settings.", err);
            }
        }
    }

    function logout() {
        ApiClient.logout();
    }
</script>

<svelte:head>
    <!-- 🐱 -->
    <title>{CommonHelper.joinNonEmpty([$pageTitle, $appName], " - ")}</title>

    {#if window.location.protocol == "https:"}
        <link rel="shortcut icon" type="image/png" href="./images/favicon/favicon_prod.png" />
    {/if}
</svelte:head>

<div class="app-layout">
    {#if $superuser?.id && showAppSidebar}
        <header class="app-header">
            <div class="workspace-bar">
                <a href="/" class="logo" use:link><Brand /></a>
                {#if $appName && $appName !== "BosBase"}
                    <span class="workspace-name txt-ellipsis" title={$appName}>{$appName}</span>
                {/if}
                <div class="workspace-actions">
                    <LanguageSwitcher />
                    <ThemeSwitcher />
                    <div
                        tabindex="0"
                        role="button"
                        aria-label="Logged superuser menu"
                        class="thumb thumb-circle link-hint"
                        title={$superuser.email}
                    >
                        <span class="initials">{CommonHelper.getInitials($superuser.email)}</span>
                        <Toggler class="dropdown dropdown-nowrap">
                            <div class="txt-ellipsis current-superuser" title={$superuser.email}>
                                {$superuser.email}
                            </div>
                            <hr />
                            <a
                                href="/collections?collection=_superusers"
                                class="dropdown-item closable"
                                role="menuitem"
                                use:link
                            >
                                <i class="ri-shield-user-line" aria-hidden="true" />
                                <span class="txt">{$_("common.role.admin")}</span>
                            </a>
                            <a href="/settings/mail" class="dropdown-item closable" role="menuitem" use:link>
                                <i class="ri-mail-line" aria-hidden="true" />
                                <span class="txt">{$_("common.menu.smtpConfig")}</span>
                            </a>
                            <a href="/settings/storage" class="dropdown-item closable" role="menuitem" use:link>
                                <i class="ri-archive-drawer-line" aria-hidden="true" />
                                <span class="txt">{$_("common.menu.storageConfig")}</span>
                            </a>
                            <hr />
                            <button type="button" class="dropdown-item closable" role="menuitem" on:click={logout}>
                                <i class="ri-logout-circle-line" aria-hidden="true" />
                                <span class="txt">{$_("common.action.logout")}</span>
                            </button>
                        </Toggler>
                    </div>
                </div>
            </div>
            <nav class="main-menu">
                {#each sections as [path, icon, label]}
                    <a
                        href="/{path}"
                        class="menu-item"
                        use:link
                        use:active={{ path: "/" + path + "/?.*", className: "current-route" }}
                    >
                        <i class="ri-{icon}-line" aria-hidden="true" />
                        {$_(label)}
                    </a>
                {/each}
            </nav>
        </header>
    {/if}

    <div class="app-body">
        <Router {routes} on:routeLoading={handleRouteLoading} on:conditionsFailed={handleRouteFailure} />

        <Toasts />
    </div>
</div>

<Confirmation />

{#if showAppSidebar && !isTinyMCEPreloaded}
    <div class="tinymce-preloader hidden">
        <TinyMCE
            conf={CommonHelper.defaultEditorOptions()}
            on:init={() => {
                isTinyMCEPreloaded = true;
            }}
        />
    </div>
{/if}

<style>
    .current-superuser {
        padding: 10px;
        max-width: 200px;
        color: var(--txtHintColor);
    }
</style>
