package main

import "m31labs.dev/gosx"

type ShellProps struct {
	Title string
	Prefix string
	Menu gosx.Node
	Body gosx.Node
}

func Shell(props ShellProps) gosx.Node {
	return <html lang="en">
		<head>
			<meta charset="utf-8" />
			<meta name="viewport" content="width=device-width, initial-scale=1" />
			<title>{"Buckley / " + props.Title}</title>
			<link rel="stylesheet" href={props.Prefix + "style.css"} />
			<link rel="icon" href={props.Prefix + "favicon.png"} />
		</head>
		<body>
			<a class="skip" href="#content">Skip to content</a>
			<header class="top">
			<div>
				<a class="brand" href={props.Prefix + "index.html"}>
					<img src={props.Prefix + "favicon.png"} alt="" />
					<span>Buckley</span>
				</a>
				<nav>
					<button id="open-search" type="button" data-prefix={props.Prefix}>Search</button>
					<a href={props.Prefix + "CLI.html"}>CLI reference</a>
					<a href={props.Prefix + "context-economy.html"}>Context guide</a>
					<a href="https://github.com/odvcencio/buckley">GitHub</a>
				</nav>
			</div>
			</header>
			<dialog id="doc-search" aria-label="Search documentation">
				<div class="doc-search-head">
					<label for="query">Search documentation</label>
					<button id="close-search" type="button" aria-label="Close search">Close</button>
				</div>
				<input id="query" type="search" autocomplete="off" spellcheck="false" placeholder="Type to search guides and reference" />
				<p id="search-status" aria-live="polite"></p>
				<ol id="matches"></ol>
			</dialog>
			<div class="frame">
				<aside>
					<nav class="menu">{props.Menu}</nav>
				</aside>
					<details class="mobile">
						<summary>Browse guides</summary>
						<nav class="menu">{props.Menu}</nav>
					</details>
				<main id="content">{props.Body}</main>
			</div>
			<footer>
				<a href="https://github.com/odvcencio/gosx">Built with GoSX</a>
			</footer>
			{gosx.El("script", gosx.Attrs(gosx.Attr("src", props.Prefix + "search-index.js")))}
			{gosx.El("script", gosx.Attrs(gosx.Attr("src", props.Prefix + "search.js")))}
		</body>
		</html>
}

func Lab() gosx.Node {
	return <article class="lab">
		<h1>Context lab</h1>
		<p class="lead">Give a worker 450 bytes of Go source. Which lines let it answer the question?</p>
		<fieldset class="demo">
			<legend>How many times can the emergency loop run?</legend>
			<input id="prefix" name="mode" type="radio" />
			<label for="prefix">First lines</label>
			<input id="early" name="mode" type="radio" />
			<label for="early">First ranking</label>
			<input id="ranked" name="mode" type="radio" checked />
			<label for="ranked">Tuned ranking</label>
			<div class="example first">
				<p class="file">context_projection.go · 450 bytes</p>
				<pre><code>{"func packProjectionToRequestBudget(messages []model.Message, requestBudget, requestOverhead int, opts EfficientContextOptions) []model.Message {\n\t// Prepare the history once. Each mutable squeeze gets an independent\n\t// clone so earlier attempts cannot prune evidence from a later candidate\n\t// and the prepared history stays reusable.\n\tprepared, protectedExchanges, rootTaskIndex := prepareModelMessages(messages, opts)\n\tensureProtected := func() {\n"}</code></pre>
				<p class="answer"><strong>Unknown.</strong> This excerpt ends before either loop.</p>
			</div>
			<div class="example early">
				<p class="file">context_projection.go · 448 bytes</p>
				<pre><code>{"[excerpt]\n2: \t// Prepare the history once. Each mutable squeeze gets an independent\n3: \t// clone so earlier attempts cannot prune evidence from a later candidate\n9: \t\t}\n10: \t}\n41: \t// A pinned continuation prefix or a protocol-critical tool tail can be\n42: \t// larger than the normal floor. Retain the existing emergency squeeze for\n43: \t// that exceptional case, rather than relaxing those correctness invariants.\n44: \topts.MaxBytes = minimumBytes"}</code></pre>
				<p class="answer"><strong>Unknown.</strong> The first ranking found the comment about the emergency squeeze but left out the loop.</p>
			</div>
			<div class="example packed">
				<p class="file">context_projection.go · 450 bytes</p>
				<pre><code>{"[excerpt]\n2: \t// Prepare the history once. Each mutable squeeze gets an independent\n3: \t// clone so earlier attempts cannot prune evidence from a later candidate\n25: \tfor attempt := 0; attempt < 8 && low <= high; attempt++ {\n32: \t\t\tlow = mid + 1\n41: \t// A pinned continuation prefix or a protocol-critical tool tail can be\n42: \t// larger than the normal floor. Retain the existing emergency squeeze for\n45: \tfor attempt := 0; attempt < 5; attempt++ {"}</code></pre>
				<p class="answer"><strong>At most five.</strong> Line 45 sets the emergency limit. Line 25 belongs to the earlier binary search.</p>
			</div>
		</fieldset>
		<h2>Try it locally</h2>
		<p>These snapshots use the same function at v0.11.6 and a 450-byte cap. To reproduce the tuned view, build Buckley from the current checkout and use the command below. Line numbers start at the first line you supply.</p>
		<pre><code>{"mkdir -p dist\ngo build -o dist/buckley ./cmd/buckley\ngit show v0.11.6:pkg/conversation/context_projection.go |\n  sed -n '103,166p' |\n  dist/buckley agent context --bytes 450 --query 'What is the maximum number of attempts in the emergency squeeze loop after binary search fails?'"}</code></pre>
		<details>
			<summary>Consult a second model in chat</summary>
			<p>A consultant sees only the question. Include the decisive line and ask for a specific check.</p>
			<pre><code>{"/consult openrouter/meta/muse-ember-1.1:free --effort minimal How many times can a loop run if it starts at 0, stops before 5 and increments by 1?"}</code></pre>
			<p>The reply joins the conversation at the next request boundary. Use <code>/model</code> to switch the main model instead.</p>
		</details>
		<details>
			<summary>Distribute a swarm</summary>
			<p>Send workers to explicitly trusted peers at the same Git commit. Repeat <code>--tailnet</code> once per peer.</p>
			<pre><code>{"cat <<'JSON' | dist/buckley agent swarm --tailnet alice@peer-one:/path/to/checkout --tailnet bob@peer-two:/path/to/checkout --file -\n{\n  \"model\": \"openrouter/meta/muse-ember-1.1:free\",\n  \"workers\": [\n    {\"initial_task\": \"Read go.mod and identify the required Go version.\", \"allowed_tools\": [\"read_file\"]},\n    {\"initial_task\": \"Run go test ./pkg/version and report its status.\", \"allowed_tools\": [\"run_verification\"]}\n  ],\n  \"max_concurrency\": 2,\n  \"timeout_seconds\": 300\n}\nJSON"}</code></pre>
			<p>For <a href="CLI.html#remote-edits">remote edits</a>, add <code>--tailnet-write</code>, grant <code>edit_file</code> and declare tracked targets. Review the returned patch before applying it.</p>
		</details>
		<details>
			<summary>Review under a cap</summary>
			<p>Limit the whole review to 12 model requests and each reply to 2,048 tokens.</p>
			<pre><code>{"buckley buckbot --max-model-requests 12 --max-output-tokens 2048 --budget-tokens 40k:8k"}</code></pre>
			<p>See the <a href="context-economy.html">context guide</a> for how caps and context packing work.</p>
		</details>
		<p><a href="CLI.html">CLI reference</a> · <a href="context-economy.html">Context guide</a></p>
	</article>
}
