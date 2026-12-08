mod routes;

use std::borrow::Cow;

use gpui_kit::component::{
    Icon, IconName, Sizable, Theme, ThemeMode,
    button::{Button, ButtonVariants},
    h_flex,
    input::{Input, InputEvent, InputState},
    v_flex,
};
use gpui_kit::{prelude::FluentBuilder as _, *};
use routes::{Filter, Route, Source};

/// The palette: navy ink, and one colour per reach that warms as a route is exposed further.
mod palette {
    use gpui_kit::{Hsla, rgb};

    pub fn ink() -> Hsla {
        rgb(0x0e1424).into()
    }
    pub fn deck() -> Hsla {
        rgb(0x161f35).into()
    }
    pub fn rule() -> Hsla {
        rgb(0x243049).into()
    }
    pub fn chalk() -> Hsla {
        rgb(0xe8edf7).into()
    }
    pub fn haze() -> Hsla {
        rgb(0x8391ad).into()
    }
    /// Reachable from this machine: every route.
    pub fn machine() -> Hsla {
        rgb(0xa5b4fc).into()
    }
    /// Reachable from the tailnet.
    pub fn tailnet() -> Hsla {
        rgb(0x2dd4bf).into()
    }
    /// Reachable from the internet.
    pub fn internet() -> Hsla {
        rgb(0xf5a524).into()
    }
    pub fn gone() -> Hsla {
        rgb(0xf87171).into()
    }
}

const SANS: &str = "Mona Sans";
const SANS_WIDE: &str = "Mona Sans Expanded";
const MONO: &str = "Monaspace Neon";

const FONTS: [&[u8]; 6] = [
    include_bytes!("../assets/fonts/MonaSans-Regular.ttf"),
    include_bytes!("../assets/fonts/MonaSans-Medium.ttf"),
    include_bytes!("../assets/fonts/MonaSans-SemiBold.ttf"),
    include_bytes!("../assets/fonts/MonaSansExpanded-Bold.ttf"),
    include_bytes!("../assets/fonts/MonaspaceNeon-Regular.otf"),
    include_bytes!("../assets/fonts/MonaspaceNeon-Medium.otf"),
];

enum Load {
    Loading,
    Loaded(Vec<Route>),
    Failed(String),
}

struct RoutesView {
    source: Source,
    load: Load,
    filter: Filter,
    search: Entity<InputState>,
    _search_events: Subscription,
}

impl RoutesView {
    fn new(source: Source, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let search = cx.new(|cx| {
            InputState::new(window, cx).placeholder("Search hosts, ports, checkouts, slugs")
        });
        search.update(cx, |state, cx| state.focus(window, cx));
        let _search_events = cx.subscribe_in(&search, window, |_, _, event: &InputEvent, _, cx| {
            if matches!(event, InputEvent::Change) {
                cx.notify();
            }
        });
        let mut view = Self {
            source,
            load: Load::Loading,
            filter: Filter::All,
            search,
            _search_events,
        };
        view.reload(cx);
        view
    }

    /// Re-reads the routes off the UI thread.
    fn reload(&mut self, cx: &mut Context<Self>) {
        self.load = Load::Loading;
        cx.notify();
        let source = self.source.clone();
        cx.spawn(async move |this, cx| {
            let result = cx
                .background_executor()
                .spawn(async move { routes::load(&source) })
                .await;
            this.update(cx, |this, cx| {
                this.load = match result {
                    Ok(routes) => Load::Loaded(routes),
                    Err(e) => Load::Failed(e),
                };
                cx.notify();
            })
            .ok();
        })
        .detach();
    }
}

fn shorten_home(dir: &str) -> String {
    match std::env::var("HOME") {
        Ok(home) if !home.is_empty() => match dir.strip_prefix(&home) {
            Some(rest) if rest.is_empty() || rest.starts_with('/') => format!("~{rest}"),
            _ => dir.to_string(),
        },
        _ => dir.to_string(),
    }
}

fn open_url(url: String) -> impl Fn(&ClickEvent, &mut Window, &mut App) + 'static {
    move |_, _, cx| cx.open_url(&url)
}

/// Three concentric rings: this machine (the dot), the tailnet, the internet. A ring is lit in
/// its colour when the route reaches that far.
fn reach_glyph(size: f32, tailnet: bool, internet: bool, gone: bool) -> Div {
    let ring = |lit: bool, color: Hsla| if lit { color } else { palette::rule() };
    let stroke = if size >= 32. { px(2.) } else { px(1.5) };
    let dot = if gone {
        palette::gone()
    } else {
        palette::machine()
    };
    div()
        .flex_none()
        .size(px(size))
        .rounded_full()
        .border(stroke)
        .border_color(ring(internet, palette::internet()))
        .flex()
        .items_center()
        .justify_center()
        .child(
            div()
                .size(px(size * 0.62))
                .rounded_full()
                .border(stroke)
                .border_color(ring(tailnet, palette::tailnet()))
                .flex()
                .items_center()
                .justify_center()
                .child(div().size(px(size * 0.26)).rounded_full().bg(dot)),
        )
}

impl Render for RoutesView {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let query = self.search.read(cx).value().to_string();
        let all: &[Route] = match &self.load {
            Load::Loaded(routes) => routes,
            _ => &[],
        };

        let owners = routes::group(all, Filter::All, "").len();
        let groups = routes::group(all, self.filter, &query);
        let shown: usize = groups.iter().map(|g| g.routes.len()).sum();
        let gone = all.iter().filter(|r| r.gone()).count();

        let tier =
            |filter: Filter, label: &str, color: Hsla, glyph: Div, cx: &mut Context<Self>| {
                let selected = self.filter == filter;
                let count = all
                    .iter()
                    .filter(|r| routes::matches(r, filter, &query))
                    .count();
                h_flex()
                    .id(label.to_string())
                    .gap_3()
                    .pl_3()
                    .pr_4()
                    .py_2()
                    .rounded(px(10.))
                    .border_1()
                    .cursor_pointer()
                    .when(selected, |t| t.border_color(color).bg(color.opacity(0.1)))
                    .when(!selected, |t| {
                        t.border_color(palette::rule())
                            .hover(|s| s.bg(palette::deck()))
                    })
                    .child(glyph)
                    .child(
                        v_flex()
                            .child(
                                div()
                                    .font_family(SANS_WIDE)
                                    .font_weight(FontWeight::BOLD)
                                    .text_size(px(20.))
                                    .line_height(px(22.))
                                    .text_color(if selected { color } else { palette::chalk() })
                                    .child(count.to_string()),
                            )
                            .child(
                                div()
                                    .text_xs()
                                    .text_color(palette::haze())
                                    .child(label.to_string()),
                            ),
                    )
                    .on_click(cx.listener(move |this, _, _, cx| {
                        this.filter = filter;
                        cx.notify();
                    }))
            };

        let header = h_flex()
            .px_6()
            .pt_6()
            .pb_5()
            .gap_4()
            .bg(linear_gradient(
                180.,
                linear_color_stop(palette::deck(), 0.),
                linear_color_stop(palette::ink(), 1.),
            ))
            .child(reach_glyph(44., true, true, false))
            .child(
                v_flex()
                    .gap_0p5()
                    .child(
                        div()
                            .font_family(SANS_WIDE)
                            .font_weight(FontWeight::BOLD)
                            .text_size(px(24.))
                            .line_height(px(28.))
                            .child("devingress"),
                    )
                    .child(
                        div()
                            .text_sm()
                            .text_color(palette::haze())
                            .child(format!("{} routes in {owners} checkouts", all.len())),
                    ),
            )
            .child(div().flex_1())
            .child(tier(
                Filter::All,
                "This machine",
                palette::machine(),
                reach_glyph(22., false, false, false),
                cx,
            ))
            .child(tier(
                Filter::Tailnet,
                "Tailnet",
                palette::tailnet(),
                reach_glyph(22., true, false, false),
                cx,
            ))
            .child(tier(
                Filter::Public,
                "Internet",
                palette::internet(),
                reach_glyph(22., true, true, false),
                cx,
            ));

        let toolbar = h_flex()
            .px_6()
            .pb_4()
            .gap_2()
            .border_b_1()
            .border_color(palette::rule())
            .child(
                div().flex_1().child(
                    Input::new(&self.search)
                        .prefix(
                            Icon::new(IconName::Search)
                                .small()
                                .text_color(palette::haze()),
                        )
                        .cleanable(true),
                ),
            )
            .when(gone > 0 || self.filter == Filter::Gone, |t| {
                let selected = self.filter == Filter::Gone;
                t.child(
                    Button::new("gone")
                        .when(selected, |b| b.danger())
                        .when(!selected, |b| b.ghost())
                        .label(format!("{gone} gone"))
                        .tooltip("Checkouts whose directory no longer exists")
                        .on_click(cx.listener(move |this, _, _, cx| {
                            this.filter = if selected { Filter::All } else { Filter::Gone };
                            cx.notify();
                        })),
                )
            })
            .child(
                Button::new("reload")
                    .ghost()
                    .icon(IconName::RefreshCw)
                    .tooltip("Reload routes")
                    .on_click(cx.listener(|this, _, _, cx| this.reload(cx))),
            );

        let body = div()
            .id("routes")
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .pb_6()
            .map(|body| match &self.load {
                Load::Loading => body.child(notice("Reading routes…")),
                Load::Failed(e) => body.child(
                    v_flex()
                        .mx_6()
                        .mt_6()
                        .p_4()
                        .gap_1()
                        .rounded(px(10.))
                        .border_1()
                        .border_color(palette::gone().opacity(0.6))
                        .bg(palette::gone().opacity(0.08))
                        .child(
                            div()
                                .text_color(palette::gone())
                                .font_weight(FontWeight::MEDIUM)
                                .child(e.clone()),
                        )
                        .child(div().text_sm().text_color(palette::haze()).child(
                            "Set DEVINGRESS to the devingress binary, or pass a routes JSON file.",
                        )),
                ),
                Load::Loaded(r) if r.is_empty() => body.child(notice(
                    "No routes yet. Run devingress up in a checkout with a devingress.toml.",
                )),
                Load::Loaded(_) if groups.is_empty() => body.child(notice(
                    "Nothing matches. Clear the search or pick another reach.",
                )),
                Load::Loaded(_) => body.children(
                    groups
                        .iter()
                        .enumerate()
                        .map(|(gi, group)| render_group(gi, group)),
                ),
            });

        let footer = h_flex()
            .px_6()
            .py_2()
            .gap_2()
            .border_t_1()
            .border_color(palette::rule())
            .text_xs()
            .text_color(palette::haze())
            .child(format!("{shown} of {} shown", all.len()))
            .child(div().flex_1())
            .child(div().font_family(MONO).child(self.source.describe()));

        v_flex()
            .size_full()
            .bg(palette::ink())
            .text_color(palette::chalk())
            .font_family(SANS)
            .child(header)
            .child(toolbar)
            .child(body)
            .child(footer)
    }
}

fn notice(text: &str) -> impl IntoElement {
    div()
        .mt_12()
        .w_full()
        .text_center()
        .text_color(palette::haze())
        .child(text.to_string())
}

fn render_group(gi: usize, group: &routes::Group) -> impl IntoElement {
    let path = shorten_home(group.dir);
    let (parent, leaf) = match path.rsplit_once('/') {
        Some((parent, leaf)) => (format!("{parent}/"), leaf.to_string()),
        None => (String::new(), path),
    };

    let heading = h_flex()
        .px_6()
        .pt_6()
        .pb_2()
        .gap_2()
        .items_baseline()
        .child(
            h_flex()
                .child(div().text_color(palette::haze()).child(parent))
                .child(
                    div()
                        .font_weight(FontWeight::SEMIBOLD)
                        .text_color(if group.gone {
                            palette::gone()
                        } else {
                            palette::chalk()
                        })
                        .child(leaf),
                ),
        )
        .when_some(group.name, |h, name| {
            h.child(
                div()
                    .px_2()
                    .rounded(px(6.))
                    .bg(palette::deck())
                    .text_xs()
                    .text_color(palette::machine())
                    .child(name.to_string()),
            )
        })
        .when(group.gone, |h| {
            h.child(
                div()
                    .text_xs()
                    .text_color(palette::gone())
                    .child("directory gone"),
            )
        });

    let last = group.routes.len().saturating_sub(1);
    v_flex().child(heading).children(
        group
            .routes
            .iter()
            .enumerate()
            .map(|(ri, route)| render_route(format!("{gi}-{ri}"), route, ri == last)),
    )
}

/// A host with its first label bright and the domain it shares with its neighbours muted.
fn host_label(host: &str) -> impl IntoElement {
    let (label, rest) = match host.split_once('.') {
        Some((label, rest)) => (label.to_string(), format!(".{rest}")),
        None => (host.to_string(), String::new()),
    };
    h_flex()
        .min_w_0()
        .text_size(px(15.))
        .child(
            div()
                .font_weight(FontWeight::SEMIBOLD)
                .text_color(palette::chalk())
                .child(label),
        )
        .child(div().truncate().text_color(palette::haze()).child(rest))
}

/// An upstream with its port bright: the part that tells one route from the next.
fn upstream_label(upstream: &str) -> impl IntoElement {
    let (addr, port) = match upstream.rsplit_once(':') {
        Some((addr, port)) => (format!("{addr}:"), port.to_string()),
        None => (upstream.to_string(), String::new()),
    };
    h_flex()
        .font_family(MONO)
        .text_xs()
        .child(div().text_color(palette::haze()).child(addr))
        .child(div().text_color(palette::machine()).child(port))
}

fn reach_link(
    id: String,
    icon: IconName,
    url: &str,
    color: Hsla,
    tooltip: &'static str,
) -> impl IntoElement {
    let shown = url.trim_start_matches("https://").to_string();
    h_flex()
        .id(SharedString::from(id))
        .gap_1p5()
        .px_2()
        .py_1()
        .rounded(px(6.))
        .text_xs()
        .text_color(color)
        .cursor_pointer()
        .hover(|s| s.bg(color.opacity(0.12)))
        .tooltip(move |window, cx| {
            gpui_kit::component::tooltip::Tooltip::new(tooltip).build(window, cx)
        })
        .child(Icon::new(icon).xsmall())
        .child(shown)
        .on_click(open_url(url.to_string()))
}

fn render_route(key: String, route: &Route, last: bool) -> impl IntoElement {
    let row = h_flex()
        .id(SharedString::from(format!("row-{key}")))
        .mx_3()
        .px_3()
        .py_2p5()
        .gap_3()
        .rounded(px(8.))
        .when(!last, |r| {
            r.border_b_1().border_color(palette::rule().opacity(0.5))
        })
        .hover(|s| s.bg(palette::deck()));

    match route {
        Route::Site(site) => {
            let tailnet = !site.remote_url.is_empty();
            let internet = !site.public_url.is_empty();
            let url = site.url.clone();
            row.child(reach_glyph(18., tailnet, internet, site.gone))
                .child(
                    v_flex()
                        .flex_1()
                        .min_w_0()
                        .gap_0p5()
                        .child(host_label(&site.host))
                        .child(upstream_label(&site.upstream)),
                )
                .when(tailnet, |r| {
                    r.child(reach_link(
                        format!("remote-{key}"),
                        IconName::Network,
                        &site.remote_url,
                        palette::tailnet(),
                        "Open on the tailnet",
                    ))
                })
                .when(internet, |r| {
                    r.child(reach_link(
                        format!("public-{key}"),
                        IconName::Globe,
                        &site.public_url,
                        palette::internet(),
                        "Open on the internet",
                    ))
                })
                .child(
                    Button::new(SharedString::from(format!("copy-{key}")))
                        .ghost()
                        .small()
                        .icon(IconName::Copy)
                        .tooltip("Copy URL")
                        .on_click({
                            let url = url.clone();
                            move |_, _, cx| {
                                cx.write_to_clipboard(ClipboardItem::new_string(url.clone()))
                            }
                        }),
                )
                .child(
                    Button::new(SharedString::from(format!("open-{key}")))
                        .ghost()
                        .small()
                        .icon(IconName::ExternalLink)
                        .tooltip("Open")
                        .on_click(open_url(url)),
                )
        }
        Route::Path(path) => row.child(reach_glyph(18., false, false, path.gone)).child(
            v_flex()
                .flex_1()
                .gap_0p5()
                .child(
                    h_flex()
                        .gap_2()
                        .text_size(px(15.))
                        .child(
                            div()
                                .font_family(MONO)
                                .font_weight(FontWeight::MEDIUM)
                                .child(path.prefix.clone()),
                        )
                        .child(
                            div()
                                .text_xs()
                                .text_color(palette::haze())
                                .child("path on every site"),
                        ),
                )
                .child(upstream_label(&path.upstream)),
        ),
    }
}

/// Points gpui-component's theme at the palette and fonts, so its input, buttons and tooltips
/// match the rest of the window.
fn apply_theme(cx: &mut App) {
    Theme::change(ThemeMode::Dark, None, cx);
    let theme = Theme::global_mut(cx);
    theme.font_family = SANS.into();
    theme.mono_font_family = MONO.into();
    theme.background = palette::ink();
    theme.foreground = palette::chalk();
    theme.border = palette::rule();
    theme.input = palette::rule();
    theme.muted = palette::deck();
    theme.muted_foreground = palette::haze();
    theme.secondary = palette::deck();
    theme.secondary_hover = palette::rule();
    theme.list_hover = palette::deck();
    theme.popover = palette::deck();
    theme.popover_foreground = palette::chalk();
    theme.ring = palette::tailnet();
    theme.caret = palette::tailnet();
    theme.selection = palette::tailnet().opacity(0.3);
}

fn main() {
    // `devingress-ui [routes.json]`: a file to read instead of running `devingress routes --json`.
    let source = match std::env::args().nth(1) {
        Some(path) => Source::File(path),
        None => Source::Cli(std::env::var("DEVINGRESS").unwrap_or_else(|_| "devingress".into())),
    };

    gpui_kit::application()
        .with_assets(gpui_kit::assets::Assets)
        .run(move |cx| {
            gpui_kit::init(cx);
            cx.text_system()
                .add_fonts(FONTS.iter().map(|f| Cow::Borrowed(*f)).collect())
                .expect("the bundled fonts load");
            apply_theme(cx);
            cx.on_window_closed(|cx, _| {
                if cx.windows().is_empty() {
                    cx.quit();
                }
            })
            .detach();

            let options = WindowOptions {
                window_bounds: Some(WindowBounds::Windowed(Bounds::centered(
                    None,
                    size(px(1100.), px(760.)),
                    cx,
                ))),
                titlebar: Some(TitlebarOptions {
                    title: Some("devingress".into()),
                    ..Default::default()
                }),
                app_id: Some("devingress-ui".into()),
                ..Default::default()
            };
            gpui_kit::open_window(options, cx, move |window, cx| {
                cx.new(|cx| RoutesView::new(source, window, cx))
            })
            .detach_and_log_err(cx);
        });
}
