<script>
    import CommonHelper from "@/utils/CommonHelper";
    import Dragline from "@/components/base/Dragline.svelte";

    const widthStorageKey = "@superuserSidebarWidth";

    export let label;
    let expanded = false;
    let classes = "";
    export { classes as class }; // export reserved keyword

    let sidebarElem;
    let initialSidebarWidth;
    let sidebarWidth = localStorage.getItem(widthStorageKey) || null;

    $: if (sidebarWidth && sidebarElem) {
        sidebarElem.style.width = sidebarWidth;
        localStorage.setItem(widthStorageKey, sidebarWidth);
    }
</script>

<button type="button" class="sidebar-toggle" aria-expanded={expanded} on:click={() => (expanded = !expanded)}>
    <i class="ri-menu-line" aria-hidden="true" />
    {label}
    <i class={expanded ? "ri-arrow-up-s-line" : "ri-arrow-down-s-line"} aria-hidden="true" />
</button>

<aside
    bind:this={sidebarElem}
    class="page-sidebar {classes}"
    class:expanded
    on:click={(event) => {
        if (event.target.closest("a.sidebar-list-item") && !event.target.closest("button")) {
            expanded = false;
        }
    }}
>
    <slot />
</aside>

<Dragline
    on:dragstart={() => {
        initialSidebarWidth = sidebarElem.offsetWidth;
    }}
    on:dragging={(e) => {
        sidebarWidth = initialSidebarWidth + e.detail.diffX + "px";
    }}
    on:dragstop={() => {
        CommonHelper.triggerResize();
    }}
/>
