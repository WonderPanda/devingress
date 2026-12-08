//! The routes `devingress routes --json` prints, and the search and filters the window applies.

use std::process::Command;

use serde::Deserialize;

#[derive(Debug, Clone, Deserialize)]
#[serde(tag = "kind", rename_all = "lowercase")]
pub enum Route {
    Site(Site),
    Path(PathRoute),
}

#[derive(Debug, Clone, Deserialize)]
pub struct Site {
    pub url: String,
    pub host: String,
    pub upstream: String,
    pub dir: String,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub slug: String,
    #[serde(default)]
    pub gone: bool,
    #[serde(default)]
    pub remote_url: String,
    #[serde(default)]
    pub public_url: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct PathRoute {
    pub prefix: String,
    pub upstream: String,
    pub dir: String,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub slug: String,
    #[serde(default)]
    pub gone: bool,
}

impl Route {
    pub fn dir(&self) -> &str {
        match self {
            Route::Site(s) => &s.dir,
            Route::Path(p) => &p.dir,
        }
    }

    pub fn name(&self) -> Option<&str> {
        match self {
            Route::Site(s) => s.name.as_deref(),
            Route::Path(p) => p.name.as_deref(),
        }
    }

    pub fn gone(&self) -> bool {
        match self {
            Route::Site(s) => s.gone,
            Route::Path(p) => p.gone,
        }
    }

    pub fn is_remote(&self) -> bool {
        matches!(self, Route::Site(s) if !s.remote_url.is_empty())
    }

    pub fn is_public(&self) -> bool {
        matches!(self, Route::Site(s) if !s.public_url.is_empty())
    }

    /// Every field a search term can match, lowercased.
    fn haystack(&self) -> String {
        let fields: Vec<&str> = match self {
            Route::Site(s) => vec![
                &s.host,
                &s.upstream,
                &s.dir,
                s.name.as_deref().unwrap_or(""),
                &s.slug,
                &s.remote_url,
                &s.public_url,
            ],
            Route::Path(p) => vec![
                &p.prefix,
                &p.upstream,
                &p.dir,
                p.name.as_deref().unwrap_or(""),
                &p.slug,
            ],
        };
        fields.join(" ").to_lowercase()
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Filter {
    All,
    Tailnet,
    Public,
    Gone,
}

impl Filter {
    pub fn accepts(self, route: &Route) -> bool {
        match self {
            Filter::All => true,
            Filter::Tailnet => route.is_remote(),
            Filter::Public => route.is_public(),
            Filter::Gone => route.gone(),
        }
    }
}

/// True when the route passes the filter and contains every whitespace-separated term of the
/// query, case ignored.
pub fn matches(route: &Route, filter: Filter, query: &str) -> bool {
    if !filter.accepts(route) {
        return false;
    }
    let haystack = route.haystack();
    query
        .split_whitespace()
        .all(|term| haystack.contains(&term.to_lowercase()))
}

/// One owner's routes: a checkout directory plus its `up --name`, in the order the CLI prints.
pub struct Group<'a> {
    pub dir: &'a str,
    pub name: Option<&'a str>,
    pub gone: bool,
    pub routes: Vec<&'a Route>,
}

/// Groups the routes that pass the filter and query by owner, owners sorted by dir then name.
pub fn group<'a>(routes: &'a [Route], filter: Filter, query: &str) -> Vec<Group<'a>> {
    let mut groups: Vec<Group<'a>> = Vec::new();
    for route in routes.iter().filter(|r| matches(r, filter, query)) {
        let (dir, name) = (route.dir(), route.name());
        match groups.iter_mut().find(|g| g.dir == dir && g.name == name) {
            Some(g) => g.routes.push(route),
            None => groups.push(Group {
                dir,
                name,
                gone: route.gone(),
                routes: vec![route],
            }),
        }
    }
    groups.sort_by(|a, b| (a.dir, a.name).cmp(&(b.dir, b.name)));
    groups
}

pub fn parse(json: &str) -> Result<Vec<Route>, String> {
    serde_json::from_str(json).map_err(|e| format!("cannot parse routes JSON: {e}"))
}

/// Reads the routes from `source`: a JSON file when one was given, else `devingress routes
/// --json` (the binary named by $DEVINGRESS, else the one on PATH).
pub fn load(source: &Source) -> Result<Vec<Route>, String> {
    let json = match source {
        Source::File(path) => {
            std::fs::read_to_string(path).map_err(|e| format!("cannot read {path}: {e}"))?
        }
        Source::Cli(bin) => {
            let out = Command::new(bin)
                .args(["routes", "--json"])
                .output()
                .map_err(|e| format!("cannot run {bin}: {e}"))?;
            if !out.status.success() {
                let stderr = String::from_utf8_lossy(&out.stderr);
                return Err(format!("{bin} routes --json: {}", stderr.trim()));
            }
            String::from_utf8_lossy(&out.stdout).into_owned()
        }
    };
    // An empty registry prints nothing at all.
    if json.trim().is_empty() {
        return Ok(Vec::new());
    }
    parse(&json)
}

#[derive(Debug, Clone)]
pub enum Source {
    File(String),
    Cli(String),
}

impl Source {
    pub fn describe(&self) -> String {
        match self {
            Source::File(path) => path.clone(),
            Source::Cli(bin) => format!("{bin} routes --json"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const FIXTURE: &str = include_str!("../fixtures/routes.json");

    fn routes() -> Vec<Route> {
        parse(FIXTURE).unwrap()
    }

    fn hosts(routes: &[Route], filter: Filter, query: &str) -> Vec<String> {
        routes
            .iter()
            .filter(|r| matches(r, filter, query))
            .map(|r| match r {
                Route::Site(s) => s.host.clone(),
                Route::Path(p) => p.prefix.clone(),
            })
            .collect()
    }

    #[test]
    fn parses_sites_and_paths() {
        let r = routes();
        assert!(r.iter().any(|r| matches!(r, Route::Site(_))));
        assert!(r.iter().any(|r| matches!(r, Route::Path(_))));
    }

    #[test]
    fn parses_output_without_remote_or_public_fields() {
        let r = parse(
            r#"[{"kind":"site","url":"https://a.test","host":"a.test","upstream":"127.0.0.1:1",
                 "dir":"/x"}]"#,
        )
        .unwrap();
        assert!(!r[0].is_remote() && !r[0].is_public() && r[0].name().is_none());
    }

    #[test]
    fn filters_by_exposure() {
        let r = routes();
        assert_eq!(hosts(&r, Filter::Public, ""), ["docs.myapp.test"]);
        assert_eq!(
            hosts(&r, Filter::Tailnet, ""),
            ["api.myapp.test", "docs.myapp.test"]
        );
        assert_eq!(hosts(&r, Filter::Gone, ""), ["old.scratch.test"]);
    }

    #[test]
    fn every_term_must_match_case_ignored() {
        let r = routes();
        assert_eq!(hosts(&r, Filter::All, "API 5173"), Vec::<String>::new());
        assert_eq!(hosts(&r, Filter::All, "API 8080"), ["api.myapp.test"]);
        assert_eq!(hosts(&r, Filter::Tailnet, "docs"), ["docs.myapp.test"]);
    }

    #[test]
    fn groups_by_dir_and_name() {
        let r = routes();
        let groups = group(&r, Filter::All, "");
        let keys: Vec<_> = groups.iter().map(|g| (g.dir, g.name)).collect();
        assert_eq!(
            keys,
            [
                ("/home/dev/code/myapp", None),
                ("/home/dev/code/myapp", Some("docs")),
                ("/home/dev/code/scratch", None),
            ]
        );
        assert!(groups[2].gone);
    }

    #[test]
    fn empty_registry_loads_as_no_routes() {
        let dir = std::env::temp_dir().join(format!("devingress-ui-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let file = dir.join("empty.json");
        std::fs::write(&file, "").unwrap();
        let loaded = load(&Source::File(file.to_string_lossy().into_owned())).unwrap();
        assert!(loaded.is_empty());
        std::fs::remove_dir_all(dir).unwrap();
    }
}
