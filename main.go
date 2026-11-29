// Glitched: T3 Code, rebuilt in MyGo's native UI: the projects and threads
// sidebar, the chat with its work log, the composer, the diff panel, a
// command palette and the settings. Its threads are those of the engine on
// this machine, which it embeds when none runs, and of the servers it is
// paired with.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched/internal/api"
	"glitched/internal/browse/sysweb"
	"glitched/internal/client"
	"glitched/internal/daemon"
	eng "glitched/internal/engine"
	"glitched/internal/mcp"
	"glitched/internal/plugins"
	"glitched/internal/plugins/pack"
	"glitched/internal/provider/acp"
	"glitched/internal/service"
	"glitched/internal/transport"
	"glitched/wind"
)

// settings is what the settings pages edit. Most of it is only shown.
type settings struct {
	theme         string // a theme's name, or systemTheme
	accent        int
	glass         bool
	vibrancy      float64 // 0 to 1: how much of the sidebar's vibrancy shows through the background
	tintPanels    bool    // the floating panels take the glass tint too, not only the window's bars
	wind          bool    // the wind's field of glyphs behind the chat
	fontSize      float64
	timeFormat    string
	confirmDelete bool
	streaming     bool
	newThreadMode int // Local, Worktree
	notifications bool
	checkCLIs     bool // ask each machine's engine whether its CLIs have newer versions
	zen           bool // the timeline folds each turn's work into a line

	checking bool
}

type app struct {
	// post runs a func on the thread that builds the views, as the
	// manager's changes do.
	post    func(func())
	win     *mygo.Window
	router  *ui.Router
	backend *client.Manager
	// projects are the backend's threads by project, as the frame being
	// built shows them.
	projects []*project
	selected api.ID // zero: the draft
	fresh    draft
	worktree worktreeChoice  // where the next new thread runs
	repos    map[string]repo // what git said of the folders a new thread could start in
	// repoLists are each machine's cached GitHub repositories, by
	// machineKey, which the wizard's Clone step searches. repoLoose is
	// one for a machine no key names, thrown away each time the wizard
	// opens.
	repoLists map[string]*repoCache
	repoLoose *repoCache
	opened    opened
	// kids are the threads by parent, as the frame being built shows them;
	// childrenOpen the threads whose children the sidebar shows.
	kids         map[api.ID][]thread
	childrenOpen map[api.ID]bool
	// ended is each thread's last turn's end, as last seen, to tell of
	// the next once.
	ended map[api.ID]time.Time
	// questions are the picks on the question cards that wait.
	questions map[api.ID]*questionForm
	// credentials are the values typed on the credentials cards that wait,
	// until they go to the engine.
	credentials map[api.ID]*credentialsForm
	// forgotten are the threads whose credentials were forgotten from here.
	forgotten map[api.ID]bool
	// notify shows a desktop notification: nil until the window is.
	notify   func(mygo.NotificationOptions)
	settings settings
	// savedSettings are the settings as last saved to settings.json, or
	// read from it; settingsOut writes it (settingsfile.go).
	savedSettings settingsFile
	// pendingTheme is a plugin's theme settings.json chose, which the app
	// started without: it shows once the plugin runs, unless the user
	// chose one meanwhile.
	pendingTheme string
	settingsOut  settingsWriter
	// theme is the frame's look, as the settings and the system choose it.
	theme theme
	// pluginThemes are the looks this app's plugins add, after the app's,
	// as its frame last read them.
	pluginThemes []theme
	// server is the Servers page's form for adding one, why the last add
	// failed, and whether one is waiting for its server to answer.
	server    client.Server
	serverErr string
	adding    bool
	// pairLabel is the This machine page's label for the next token;
	// paired, the token it minted last, shown until dismissed.
	pairLabel  string
	paired     pairing
	machineErr string
	// mint is the This machine page's form for a link, and minted the link
	// it minted last, shown until dismissed; delegate is its form for
	// adding a machine, and removed the machine it removed last.
	mint     mintForm
	minted   minted
	delegate delegateForm
	removed  string
	// control is the This machine page's draft of the control server.
	control string
	// limits are the Agents card's inputs, as read from limitsOf.
	limits   [3]float64
	limitsOf eng.Limits

	showSidebar  bool
	showDiff     bool
	showTerminal bool
	sidebarWidth float32
	// sidebarShown is the sidebar's width as this frame draws it: as
	// dragged, but never leaving the chat less than its least width.
	sidebarShown float32
	// windowW is the window's width, as this frame lays it out.
	windowW float32
	// sidebarOpen is how far the sidebar has slid in this frame, from 0
	// to 1; sidebarJump skips the next slide, for ⌘B.
	sidebarOpen float32
	// sidebarTall is how tall the sidebar was as last laid out, or the
	// window, before it was.
	sidebarTall float32
	// bottomBox is where the sidebar's bottom part, Working, Snoozed and
	// Settled, was as last laid out: zero before it was, and while none
	// shows.
	bottomBox ui.Rect
	// sidebarRows are the threads in the rows of each part of the
	// sidebar's body, as last built.
	sidebarRows map[string]map[api.ID]bool
	// sidebarPages are how many pages of threads the user had a section,
	// by its id, or a thread's children, by the thread's, show; one
	// without has one. sidebarKept are the threads shown wherever they
	// sort, past the pages: those the user chose, and those that moved
	// section.
	sidebarPages map[string]int
	sidebarKept  map[api.ID]bool
	// sectionCounts are each section's threads, as the sidebar's body last
	// counted them, for the headers its plugin places.
	sectionCounts map[category]int
	sidebarJump   bool
	// sidebarAsked is whether the user asked for the sidebar since the last
	// frame, which makes room for it at its own size.
	sidebarAsked bool
	// vibrant is whether the sidebar shows the window's vibrancy.
	vibrant bool
	// nativeGlass is whether the window's material is macOS 26's Liquid
	// Glass, which takes the app's appearance and the Glass tint; set by
	// main alone, so a test's app has the older material.
	nativeGlass bool
	// askedAppearance is the appearance last asked of the system, and
	// appliedTint the tint last handed to the window's glass (liquidglass.go).
	askedAppearance mygo.ThemeSource
	appliedTint     string
	// setAppearance and setTint hand them over: mygo's on the window, nil,
	// doing nothing, in a test, where mygo's would wait on a main thread
	// that never runs.
	setAppearance func(mygo.ThemeSource)
	setTint       func(string)
	// panelsJump shows the diff panel and the terminal without motion,
	// as when ⌘D and ⌘J toggle them.
	panelsJump bool

	draft string
	// code is the draft's pieces once it holds code blocks, which ``` and
	// Enter open: the draft is then "" (codeblock.go).
	code codeBlock
	// panes are what the draft's text areas held as last laid out, by the
	// id of the piece, 0 for the draft without blocks, and codeSeq the
	// last id given. codeFocus is where the focus goes next among them,
	// codeLast the one that had it last (focusBack), and codeCarry a text
	// area the focus left as it went (codeblock.go).
	panes     map[int]*paneState
	codeSeq   int
	codeFocus codeFocus
	codeLast  int
	codeCarry codeCarry
	// codeScroll is where the draft holding blocks is scrolled, and
	// codeReveal how many frames more it follows the caret.
	codeScroll  ui.ScrollState
	codeReveal  int
	codeScrollW float32 // the scroll's width as last laid out
	// fenceSaw is the draft as typedFence last saw it.
	fenceSaw string
	typed    string // the draft the wind last saw: typing keeps it blowing
	wind     *wind.Texture
	// The model picker: open, speed mode, and when it came on and effort
	// went Max, for their effects. Ultrafast implies fast in what the
	// engine and older clients read, as api.ModelRef does.
	pickerOpen   bool
	pickerFamily string
	pickerReveal pickerReveal
	fast         bool
	ultrafast    bool
	fastAt       time.Time
	// The effort slider's drag: held, where it was pressed and last held,
	// in levels, to tell a click from a drag, and the level the held
	// thumb last locked onto, -1 before any, which it chooses once.
	// effortPressed is set while the thumb is pressed, as the last frame
	// built it: a slider not built, as its picker closed mid-drag, sees
	// no release, so the next frame ends the hold (view). Left held, it
	// would keep the default unsaved, and the next picker opened would
	// take it for a click let go there.
	effortHeld, effortPressed   bool
	effortPressAt, effortLastAt float32
	effortLock                  int
	// effortIDs are the efforts the slider last showed: a press held as
	// they change ends, its levels being the old ones', and effortVoid
	// is set till it's let go.
	effortIDs  string
	effortVoid bool
	maxAt      time.Time
	model      modelKey
	followsCLI bool // the default's model is its provider's program's own (choice)
	// cliDefaults are the models each provider's program runs where given
	// none in a workspace, by provider and workspace, "" where it can't
	// say (draftDefaults); cliAsking those being asked, and defaultsIn the
	// workspace of the draft, "" for none or another machine's; cliEpoch
	// counts the times they were cleared, so an answer to an ask before
	// is dropped.
	cliDefaults map[[2]string]string
	cliAsking   map[[2]string]bool
	// guessed is the model and effort the picker expected each thread
	// sent from here to run, by its id, where it left the model to its
	// program: the thread shows them till the program reports its own.
	guessed    map[api.ID]choice
	defaultsIn string
	cliEpoch   int
	effort     string
	access     string // one of accessLevels
	accessOpen bool
	accessAt   time.Time // when the level last changed, for its effect
	// savedChoice is the default for a new thread as composer.json last
	// gave it, triedChoice the one last saved or tried (saveComposer),
	// and pickerLock the only family the model picker offers, a thread's
	// provider's, or "" for all.
	savedChoice choice
	triedChoice choice
	// composerFile is what composer.json held as it was last read or
	// saved, which the default is taken from again as the engines'
	// models come (askModels).
	composerFile choice
	pickerLock   string
	accessFor    api.ID // the thread whose access changed at accessAt, zero for the draft
	pickersFor   api.ID // the thread whose composer the pickers are in, zero for the draft (pickersIn)
	// The inbox: the project it's filtered to, and its closed sections.
	projectFilter map[projectKey]bool // the projects the sidebar shows; none is all
	sectionClosed map[category]bool
	sectionFold   map[category]*sectionFold // how far open each shows as it opens and shuts (foldSections)
	// rowFx is the joke playing on a thread's row, by thread.
	rowFx map[api.ID]rowGagFx
	// attachments go with the next message; pastes counts pasted images,
	// to name them.
	attachments []attachment
	// draftToEnd puts the composer's caret at the end of the draft as its
	// text area next builds, after a draft set from outside it
	// (attachQuote).
	draftToEnd bool
	// quoteCol is the column of the reply whose selection has a bar open,
	// as the pass that built its row bound it (followSelection).
	quoteCol ui.Handle
	// quote is the bar of text selected in a reply (quote.go).
	quote  quoteBar
	pastes int
	// prepping is how many attached images are being made ready to go,
	// or their thumbnails made, at most prepWorkers at once, by prepSlots;
	// prepSeq names each. waiting are the messages sent that wait for
	// their images, in order.
	prepping, prepSeq int
	prepSlots         chan struct{}
	waiting           []*outgoingSend
	// sentThumbs are sent images' pictures, by hash (draftchips.go).
	sentThumbs map[string]*sentThumb
	// The composer's autocomplete: the token it's for, whether it was
	// dismissed, its suggestions and choice, its flyout, and the projects'
	// files it suggests.
	suggestFor       string
	suggestDismissed bool
	suggestions      []suggestion
	suggestIndex     int
	suggestFly       *mygo.Window
	suggestBox       [5]int // the flyout's anchor and height, as last set
	suggestList      ui.ListState
	files            map[string][]string
	// slashLists are the providers' commands / suggests, by provider and
	// workspace.
	slashLists map[slashKey]*slashList
	// models are the models each family's engine reports (models.go);
	// pickerAt is the model button's place, and effortBox the picker's
	// effort, which the popover's height leaves room for.
	models    modelLists
	pickerAt  ui.Rect
	effortBox ui.Handle
	// The preview pane, a browser: shown, its tabs and the one shown, and
	// why its web views could not start (see browser.go).
	showPreview bool
	browser     browser
	// previewDragged is the preview's width as its edge was dragged, 0
	// until it is, and again after a double click on it.
	previewDragged float32
	// sidebarHeld and previewHeld are set while the sidebar's or the
	// preview's edge is dragged, from its first move until it is let go:
	// the chat follows it without easing. sidebarPressed and
	// previewPressed are set while the edge is pressed, as the last frame
	// built it: an edge not built, as its pane closed mid-drag, ends no
	// drag, so the next frame ends it (view), and holds nothing.
	sidebarHeld, previewHeld       bool
	sidebarPressed, previewPressed bool
	// dir is the state directory, which holds the layout (layout.go).
	dir string
	// terminalFocused is set while the terminal drawer has the keyboard,
	// as the last frame built it; it keeps the browser's keys then.
	terminalFocused bool
	// covered is whether the last pass showed one of the app's overlays,
	// which covering notes as this one builds them (overlay.go).
	covered, covering bool
	// modal is whether the last pass built showed a dialog other than the
	// palette, which holds the window's keys, ⌘K's too; modalNow notes
	// one as this pass builds it.
	modal, modalNow bool
	// covers are what the app draws over the timeline, by key, and coverN
	// how many this pass bound; over is where the frame on screen drew
	// them; and blind is whether the last pass showed one at a place the
	// app does not know, which blinding notes as this one builds them
	// (overlay.go).
	covers          map[coverKey]*ui.Handle
	coverN          int
	over            []ui.Rect
	blind, blinding bool
	// zap is a request's answers just answered, breaking up as they go;
	// answerAt where the waiting request's answers were last laid out.
	zap      approvalZap
	answerAt answerRow
	// drawn is where the last frame drew each waiting card this frame's
	// timeline built, and drew the same for the frame before; laidAt is
	// when the last frame drew, as this frame's timeline found it, and
	// builtAt when this frame's timeline was built; keyed is the request
	// ⌘⏎ and ⇧⌘D answer, as the last frame found it, and keyedSince when
	// a frame first showed it so, zero until one did.
	drawn, drew     map[api.ID]sight
	laidAt, builtAt time.Time
	keyed           api.ID
	keyedSince      time.Time
	// reads are what the window showed of each waiting card; chord is
	// when ⌘ went down, zero while it is up; spent is whether a ⌘⏎ since
	// ⌘ went down sent or queued the draft, asked from the selection bar,
	// or saved a queued message's edit: that chord answers no card, and
	// its ⌘⏎ in the composer, held on or still to take once ⌘ is up,
	// sends or stops nothing more, until ⌘ next goes down. Each frame
	// keeps both, on any page. pressing is the press of a request's
	// answers the pointer holds.
	reads    map[api.ID]*reading
	chord    time.Time
	spent    bool
	pressing pressAt
	// quick is the quick-ask panel over every app.
	quick quickAsk
	// quitting is set as a quit starts, for the windows that hide rather
	// than close to let it close them.
	quitting bool
	// nextTurn runs a func on the main loop's next turn; nil in tests.
	nextTurn func(func())
	// leavingFullScreen, while the window leaves full screen to hide on
	// macOS, drops that hide: its listener off, its fallback disarmed.
	leavingFullScreen func()
	// lists are the threads' timelines, by thread.
	lists map[api.ID]*ui.ListState
	// listed are, by thread, what its timeline listed last (timelineMemo).
	listed map[api.ID]*timelineMemo
	// markers are, by thread, what its turn markers keep from frame to
	// frame.
	markers     map[api.ID]*markerState
	markerTicks markerTicks
	// rows are the threads' timelines' rows, by thread, as rowsOf
	// derives them; posts counts the changes posted to the window, after
	// which they are derived again.
	rows  map[api.ID]*rowsCache
	posts uint64
	// recentThreads are the threads, the most recently updated first.
	recentThreads recentThreads
	// sorted are the threads in the sidebar's sections, as sortThreads
	// last sorted them. filterEdits and fxEdits count the changes to the
	// project filter and the rows' jokes, which move threads too.
	sorted               sortedThreads
	filterEdits, fxEdits uint64
	// added are the folders added as projects on this machine, as
	// projects.json holds them; addedEdits counts their changes, which
	// the sidebar's projects follow.
	added      []addedProject
	addedEdits uint64
	// marks are the projects' marks as marks.json holds them, in the order
	// the projects were first seen; marksRead is the file as last read or
	// written here, marksShown the names they were last settled for, and
	// drawnMarks each name's mark to draw; marksHeld is whether marks.json
	// is one this version doesn't write.
	marks        []projectMark
	marksRead    marksFile
	marksShown   string
	drawnMarks   map[string]projectMark
	marksHeld    bool
	marksUnsaved bool
	// lastProject is the folder of the project the last thread on each
	// machine was started in, by machineKey, as last-project.json holds
	// it.
	lastProject map[string]string
	// The diff panel: each file's viewer, by thread and path, and their
	// layout.
	diffs      map[diffKey]*fileDiff
	reading    map[diffKey]diffRead // files being read for diffs
	readGen    uint64
	diffLayout editor.DiffLayout
	// diffWrap wraps the diff's long lines.
	diffWrap bool
	// diffFile is the file each thread's diff shows, by path.
	diffFile map[api.ID]string
	// subagentStep is the step whose native subagent each thread's panel
	// shows, by item, while it is open.
	subagentStep map[api.ID]subagentSel
	subagentMade subagentMade
	// shells are the terminal drawer's shells, by environment and workspace.
	shells map[shellKey]*shell
	// windDraw paints the wind's field behind the chat, as the frame's
	// pane has it.
	windDraw func(p *ui.Painter, r ui.Rect)
	// roomBeside is the window's width beside the sidebar, and chatWidth
	// the chat's, as the last frame laid them out: the panels size to the
	// one and the header to the other.
	roomBeside, chatWidth float32
	// headerGive is what the header gives way to fit its row.
	headerGive headerGive
	// effortFlow is the light flowing through the effort bar.
	effortFlow flowState
	// composerOpened is the composer brought back to its full size by a
	// click while compact, until the end of the thread shows again.
	composerOpened bool
	// The composer's morph in this frame, for the open thread: how far
	// from compact (0) to full (1), and how far Jump to latest has come
	// in; and, as the last frames measured them, the card's compact and
	// full heights, and the row below it.
	composerK, jumpK              float32
	cardCompactH, cardFullH, envH float32
	// cardH is the card's height as the last frame of a morph set it.
	cardH float32
	// cardFor is the look the card's heights were measured in, cardLaid
	// the one it was laid out in the frame before.
	cardFor, cardLaid cardLook
	// composerRest is the composer at rest, as it was the frame before;
	// composerSeen the threads it has been shown over.
	composerRest bool
	composerSeen map[api.ID]bool
	// The hero (hero.go): dockK is how far the composer is from the hero
	// (0) to its dock (1) in this frame, dockJump makes it jump there, for
	// ⌘N, and paneAt is the chat pane, as last laid out; leaving
	// is the thread last left for a hero, whose transcript fades out as
	// the composer lifts, and arrived the last to leave the hero, at
	// arrivedAt, whose row slides into the sidebar.
	dockK     float32
	dockJump  bool
	paneAt    ui.Rect
	leaving   api.ID
	arrived   api.ID
	arrivedAt time.Time
	// aboveH is the height of what's over the composer card, the agents
	// strip, as last measured.
	aboveH float32
	// piecesH is the height of the composer's chips and an edit's bar
	// over its text area, as last laid out.
	piecesH float32
	// composerH is the composer's frame, the card with what's over and
	// under it, which a draft grows over the timeline; composerAt is where
	// the frame on screen drew it (lookOver).
	composerH  ui.Handle
	composerAt ui.Rect
	// composerIn draws composer.input in this frame's composer, for the
	// plugin that places it; composerAround is the room the plugin's
	// layout takes around it, as last laid out, zero in Glitched's own.
	composerIn     func(*ui.Context)
	composerAround struct{ w, h float32 }
	// The agents strip: over whose composer the panel is open, and showing
	// all its rows past five; in this frame, how far from pill (0) to panel
	// (1), the panel's height as it heads for its rows', and the pill's
	// width as its label last measured; and the thread it was last shown
	// for, moving to another closing it.
	agentsOpen, agentsAll         map[api.ID]bool
	agentsK, agentsH, agentsPillW float32
	agentsFor                     api.ID
	// shownAll are the texts of requests' cards shown all, not cut.
	shownAll map[cardText]bool
	// draftArea is the full composer's text area, and draftLine the
	// compact composer's line.
	draftArea, draftLine ui.Handle
	// chosen is the thread a person chose, until its composer, at rest,
	// has the focus, and asked the editor its focus was asked for.
	chosen api.ID
	asked  *ui.Handle
	// revealing is the thread opened from the palette, or by a plugin,
	// till its sidebar row has scrolled into view.
	revealing api.ID
	// steers are the messages sent from the composer, until each lands
	// or fails, by command.
	steers map[api.ID]steer
	// continues are the threads Continue all continues, in order.
	continues []continuing
	// queueEditing is the queued message being edited in the composer
	// (queueedit.go), editSeq counts the edits, and queueSaves are the
	// edits saved on their way to the engine, oldest first.
	queueEditing queueEdit
	editSeq      int
	queueSaves   []queueSave
	// queueRefocus is the queued message whose Edit takes the focus back
	// as its edit ends, and queueEditButton that Edit.
	queueRefocus    api.ID
	queueEditButton ui.Handle
	// queueH is the height of the queue's card over the composer in this
	// frame, growing or folding (queueMorph): queueFor's, the thread's
	// whose queue it is, laid out at queueAtW. queueShown are the rows it
	// draws, those that went fading among them, queueFade how far in each
	// is, and queueRowHs their heights as last laid out, queueRowH the
	// last row's.
	queueH      float32
	queueTarget float32
	queueFor    string
	queueAtW    float32
	queueShown  []queueShownRow
	queueFade   map[api.ID]float32
	queueRowHs  map[api.ID]float32
	queueRowH   float32
	// queueOrder is the queue's messages as last drawn.
	queueOrder []api.ID
	// snoozeFor is the thread whose snooze popover is open; popoverOpen
	// says a plugin's popover drew open, as its row's actions are drawn.
	snoozeFor   api.ID
	popoverOpen bool
	// snoozeWake is when the next snoozed thread comes back.
	snoozeWake time.Time
	// renaming is the thread whose title is being edited in its row, and
	// renameDraft the title as typed; renameFocused once the input has
	// had the focus, so that losing it ends the edit.
	renaming      api.ID
	renameDraft   string
	renameFocused bool
	// deleting is the thread the alert asks about deleting.
	deleting   thread
	deleteOpen bool
	// deleteChanges are the changes git doesn't ignore in the worktrees
	// the alert's delete would remove, -1 where none can tell, and
	// deleteCounted those worktrees' threads.
	deleteChanges int
	deleteCounted []api.ID
	// removing is the project the alert asks about removing, by key, so
	// that it removes the threads the project has as it's confirmed.
	removing   projectKey
	removeOpen bool
	// picking is while a folder picker is open: the New project wizard's
	// Existing folder or its Choose….
	picking bool
	// wizard is the New project wizard (wizard.go).
	wizard wizard
	// now is the frame's time, as the view builds it.
	now time.Time
	// clock and zone are what a message's time is told against: the day
	// it is, and where. Nil: the frame's time, and the system's zone.
	clock func() time.Time
	zone  *time.Location
	// stamps are messages' times as their toolbars write them.
	stamps map[stampKey][2]string

	cmdkOpen  bool
	cmdkQuery string
	cmdkIndex int
	// cmdkHits are the messages found for cmdkHitsQuery; cmdkSearched is
	// the query searched last, its search the cmdkSearchGen-th.
	cmdkHits      []client.SearchMatch
	cmdkHitsQuery string
	cmdkSearched  string
	cmdkSearchGen int
	// cmdkOpens counts the palette's openings, each a copy of its own of
	// the palette component, which none of the last one's state shows in.
	cmdkOpens int
	cmdkList  ui.ListState

	customACP     acp.CustomProfile
	customACPArgs string
	customACPErr  string
	// customACPMachine is the server whose custom ACP providers the card
	// shows, "" for this machine's; customACPReads are servers' answers.
	customACPMachine string
	customACPReads   map[api.ID]*customACPRead
	customACPSaving  map[api.ID]bool // servers' engines taking a change

	svcStatus  service.Status
	svcRead    time.Time // zero till the first read
	svcLoading bool
	svcDoing   svcSwitch
	svcSets    int // switches of the service, so a read begun before one is dropped
	svcErr     string
	// svcHandOver: the switch installed the service, so the engine
	// embedded here goes to it once no agent runs here.
	svcHandOver bool

	findOpen   bool
	findQuery  string
	findThread api.ID
	findIndex  int
	findFocus  bool
	findJump   bool
	// findWords: the bar opened at a search hit, and matches each word of
	// the query, as search did; findTarget is the hit's seq, till the
	// rows show it.
	findWords    bool
	findTarget   uint64
	findQueueSeq uint64
	findKey      findKey
	findRows     []findHit

	glassOffset ui.Point
	checkUntil  time.Time

	md markdown.Options
	// userMD is how the user's messages read: as replies do, their code
	// wrapped to the bubble, without math, which reads escaped brackets,
	// or autolinks, which read escaped addresses, and with links, should
	// any read, opening nothing. Strikethrough only stands in for none:
	// no extensions read as the default ones.
	userMD markdown.Options
	// userMDs are the user's messages as they show, by their entries'
	// keys.
	userMDs map[string]userMD

	// plugins are the plugins installed in the state directory, and
	// pluginPages what their pages show.
	plugins        *plugins.Host
	pluginPages    map[pluginKey]*pluginPage
	pluginControls map[pluginKey]*sessionControls
	pluginMD       markdown.Options
	// pluginLater are what plugins asked for that takes a frame: toasts
	// and the clipboard.
	pluginLater []func(c *ui.Context)
	// placeFrame is what this frame drew of the plugins' places, and
	// placeControls their inputs' values.
	placeFrame    placeFrame
	placeControls map[placeKey]*sessionControls
	// partsDrawn is who drew each component's copies, as the last frame
	// that drew it did, for Settings to say.
	partsDrawn map[string]*componentDrawn
	// frames counts the frames that drew plugins' places; scopeFrames is
	// the last that drew a thread's components, and the app's own.
	frames      int
	scopeFrames [2]int
	// pluginRecords are what the plugins were last told of the threads,
	// and pluginSections the sidebar section each was last in.
	pluginRecords  map[string]string
	pluginSections map[string]string
	// pluginMessages are the messages the plugins were told of, by thread
	// and key.
	pluginMessages map[string]*toldMessages
	// pluginFiles are the thread's changed files the plugins were told
	// of, by thread id, with each one's last edit.
	pluginFiles map[string]*toldFiles
	// showPluginTab shows pluginTabShown in the panel beside the chat.
	showPluginTab bool
	// mgr is the Managers' UI: their sidebar section, overview panel,
	// sweep popover and New manager dialog.
	mgr            managerUI
	pluginTabShown pluginTab
	pluginDark     *bool
	// pluginFocused is whether the window was in front, as plugins last
	// heard it; nil before the first frame.
	pluginFocused *bool
	// skills are what each thread's engine last said of its skills, for
	// its header.
	skills map[api.ID]*skillsRead
	// openFolder, when set, chooses a folder in place of the system's
	// dialog, as in a test.
	openFolder func() string
	stopWatch  func()
	// pluginAssets are the plugins' pictures, by plugin and file.
	pluginAssets map[string]asset
	// services reaches the plugins' services in this machine's engine.
	serviceMu sync.Mutex
	services  *transport.EndpointClient
	// pluginSource is the install field's; pluginBusy is set while an
	// install, an update or a check runs; pluginUpdates are what the last
	// check found.
	// Settings › Plugins as the user left it: pluginsView is the plugins
	// or the parts of Glitched; pluginsQuery the filter's words;
	// pluginsOpen the rows opened or closed, by folder; pluginsReveal the
	// folder of a row to scroll to once.
	pluginsView int
	// providersOpen are Settings › Providers' rows opened, by provider.
	providersOpen map[string]bool
	launches      launchState
	// clis are the remote machines' providers, and the CLI updates the
	// user ran on any machine.
	clis cliLists
	// updateRunner, when set, runs a CLI's update in the engine's place,
	// as a test has it.
	updateRunner  func(e *client.Env, name string, whenIdle bool, done func(transport.UpdateResult, error)) (cancel func())
	pluginsQuery  string
	pluginsOpen   map[string]bool
	pluginsReveal string
	pluginSource  string
	pluginBusy    bool
	pluginUpdates []pack.Found
	pluginChecked bool
	// settingDrafts are text settings as typed, by plugin and setting,
	// until saved.
	settingDrafts map[string]string

	// stopAgents stops serving agents the browser (serveAgents).
	stopAgents func() error
}

// newApp is the app on the engines its state directory dir names. The
// manager posts its changes through post, which runs them on the thread
// that builds the views. An engine it embeds serves as engine has it, or
// with the fake for every provider when engine is nil, as in a test.
func newApp(dir string, engine func(*daemon.Config), detect func(context.Context) (api.Tailnet, error), post func(func())) *app {
	a := &app{
		dir:            dir,
		router:         newRouter(),
		wind:           wind.New(rand.Uint32(), nil),
		ended:          map[api.ID]time.Time{},
		questions:      map[api.ID]*questionForm{},
		credentials:    map[api.ID]*credentialsForm{},
		forgotten:      map[api.ID]bool{},
		showSidebar:    true,
		sidebarWidth:   272,
		sectionClosed:  map[category]bool{catWorking: true, catSnoozed: true, catSettled: true},
		sectionFold:    map[category]*sectionFold{},
		sidebarRows:    map[string]map[api.ID]bool{},
		sidebarPages:   map[string]int{},
		sidebarKept:    map[api.ID]bool{},
		sectionCounts:  map[category]int{},
		projectFilter:  map[projectKey]bool{},
		rowFx:          map[api.ID]rowGagFx{},
		shells:         map[shellKey]*shell{},
		diffs:          map[diffKey]*fileDiff{},
		reading:        map[diffKey]diffRead{},
		steers:         map[api.ID]steer{},
		post:           post,
		lists:          map[api.ID]*ui.ListState{},
		listed:         map[api.ID]*timelineMemo{},
		markers:        map[api.ID]*markerState{},
		rows:           map[api.ID]*rowsCache{},
		files:          map[string][]string{},
		slashLists:     map[slashKey]*slashList{},
		diffLayout:     editor.DiffUnified,
		diffWrap:       true,
		diffFile:       map[api.ID]string{},
		subagentStep:   map[api.ID]subagentSel{},
		childrenOpen:   map[api.ID]bool{},
		composerSeen:   map[api.ID]bool{},
		agentsOpen:     map[api.ID]bool{},
		agentsAll:      map[api.ID]bool{},
		shownAll:       map[cardText]bool{},
		drawn:          map[api.ID]sight{},
		reads:          map[api.ID]*reading{},
		covers:         map[coverKey]*ui.Handle{},
		pluginPages:    map[pluginKey]*pluginPage{},
		pluginControls: map[pluginKey]*sessionControls{},
		placeControls:  map[placeKey]*sessionControls{},
		pluginAssets:   map[string]asset{},
		settingDrafts:  map[string]string{},
		pluginsOpen:    map[string]bool{},
		providersOpen:  map[string]bool{},
		clis:           newCLILists(),
		cliDefaults:    map[[2]string]string{},
		cliAsking:      map[[2]string]bool{},
		guessed:        map[api.ID]choice{},
		pluginRecords:  map[string]string{},
		pluginSections: map[string]string{},
		pluginMessages: map[string]*toldMessages{},
		pluginFiles:    map[string]*toldFiles{},
		settings: settings{
			theme:         systemTheme,
			glass:         true,
			vibrancy:      0.7,  // the app's background at 30% over the glass, out of the box
			tintPanels:    true, // the panels take the same tint
			wind:          true,
			fontSize:      13,
			timeFormat:    "Relative",
			confirmDelete: true,
			streaming:     true,
			notifications: true,
			checkCLIs:     true,
		},
	}
	// The appearance is the system's until a theme asks for another.
	a.askedAppearance = mygo.ThemeSystem
	a.userMD.Extensions, a.userMD.WrapCode = parser.ExtStrikethrough, true
	a.userMD.OnLink = func(string) {}
	a.loadLayout()
	a.loadModels()
	a.loadComposer()
	a.loadProjects()
	a.loadMarks()
	a.loadLastProject()
	a.loadSettings()
	a.openPlugins(dir)
	a.backend = client.New(client.Config{Dir: dir, Post: func(fn func()) {
		post(func() {
			fn()
			a.changed()
		})
	}, Asked: a.notifyAsked, Engine: engine, Detect: detect, Served: servedByService(dir)})
	return a
}

// pane is the material of a floating panel: Liquid Glass, or a plain
// surface when the glass is turned off in the settings.
//
// The glass is plain, as macOS draws its own, unless the Tint panels
// setting is on: then every pane takes the one tint the Glass tint
// setting sets, as the window's vibrancy does in the sidebar and the
// headers, and the two kinds of glass, macOS's showing the desktop and
// MyGo's what the app draws under it, read as one material.
func (a *app) pane(e ui.Element, g glass.Glass) ui.Element {
	if a.settings.glass {
		if g.Tint == (ui.Color{}) && a.settings.tintPanels {
			g.Tint = a.glassTint()
		}
		return e.Material(g)
	}
	return e.Background(palette.surface).Border(a.paneBorder(), palette.border)
}

// paneBorder is the width of the border pane gives a panel: the plain
// surface's hairline, or none for the glass.
func (a *app) paneBorder() float32 {
	if a.settings.glass {
		return 0
	}
	return 1
}

// frosted is the material of what floats over the chat: the composer, the
// popovers, the palette and the toasts. In the dark it's frosted and
// untinted, as the glass would lift black behind it to a 15% grey, with a
// hairline for its rim, a shadow that takes no room. In the light it's a
// pane.
func (a *app) frosted(c *ui.Context, e ui.Element) ui.Element {
	if c.Theme().Dark && a.settings.glass {
		return e.Material(glass.Blur{Radius: 18}).Shadow(0, 0, 0, 1, palette.border)
	}
	return a.pane(e, glass.Glass{})
}

// newRouter shows pages at once: settings sections are tabs, and their
// content should not slide.
func newRouter() *ui.Router {
	r := ui.NewRouter("/")
	r.Transition = ui.TransitionNone
	return r
}

func (a *app) view(c *ui.Context) {
	a.models.inFrame, a.models.frameOffered = true, nil
	defer func() { a.models.inFrame, a.models.frameOffered = false, nil }()
	// The window's vibrancy is the system's material, in the system's
	// appearance: the sidebar shows it while the app's theme matches, and
	// the Liquid Glass setting is on.
	a.now = c.Now()
	// Whatever page shows, before any takes a key: ⌘ let go, the chord
	// is held no more; ⌘ down again, a new chord is, and it is not spent.
	// A spent chord stays spent while ⌘ is up, so every ⌘⏎ of its hold
	// that came before ⌘ went up, on however many frames they are taken,
	// finds it still spent.
	switch {
	case c.Modifiers()&ui.Cmd == 0:
		a.chord = time.Time{}
	case a.chord.IsZero():
		a.chord, a.spent = a.now, false
	}
	if !a.arrived.IsZero() && a.arrivedAt.IsZero() {
		a.arrivedAt = a.now // sentFromHero
	}
	a.sidebarHeld = a.sidebarHeld && a.sidebarPressed
	if a.previewHeld && !a.previewPressed {
		a.endPreviewDrag()
	}
	if a.effortHeld && !a.effortPressed {
		a.effortHeld = false
		if a.pickersFor.IsZero() {
			a.saveComposer()
		}
	}
	a.sidebarPressed, a.previewPressed, a.effortPressed = false, false, false
	a.saveSettings()
	a.browser.letGo(a.showPreview)
	a.sortThreads()
	a.pruneDiffs()
	a.pruneThreadState()
	a.yieldOverview()
	a.paceContinues()
	a.handOverWhenIdle()
	// A steer to a server removed since never lands.
	maps.DeleteFunc(a.steers, func(_ api.ID, s steer) bool { return !slices.Contains(a.backend.Envs(), s.env) })
	// Jokes over are gone, whether or not their rows show: a row in a
	// closed section isn't built to see its own end.
	for id, fx := range a.rowFx {
		if fx.done(a.now) {
			delete(a.rowFx, id)
		}
	}
	systemDark := c.Theme().Dark
	a.applyTheme(c)
	if a.nativeGlass && a.askedAppearance != mygo.ThemeSystem {
		// The appearance asked for is the system's from now on, though
		// this frame's theme is still the one before it.
		systemDark = a.askedAppearance == mygo.ThemeDark
	}
	if f := c.WindowActive(); a.plugins != nil && (a.pluginFocused == nil || *a.pluginFocused != f) {
		if a.pluginFocused != nil {
			a.plugins.Emit("window.focused", func(string) any { return map[string]bool{"focused": f} })
			if f {
				a.skillsStale()
			}
		}
		a.pluginFocused = &f
	}
	a.shortcuts(c)
	// The drawer sets it again as it builds with the keyboard (chat.go);
	// a frame without it, as on another page, leaves the keys the browser's.
	a.terminalFocused = false
	a.covered, a.covering = a.covering, false
	a.blind, a.blinding = a.blinding, false
	a.coverN = 0
	// Before anything this pass builds binds its cover anew.
	a.lookOver(c)
	a.vibrant = c.Vibrancy() && a.settings.glass && c.Theme().Dark == systemDark
	a.syncTint()
	if c.Vibrancy() {
		// The material shows wherever nothing paints over it.
		c.Root().Background(ui.Transparent)
	}
	root := ui.Row(c).Fill().AlignItems(ui.Stretch)
	noteGPU(root)
	w, _ := c.Size()
	a.windowW = w
	// As dragged, but capped so the chat keeps its least width; a panel
	// that still doesn't fit beside it takes its room whole (crowded).
	a.sidebarShown = a.sidebarWidth
	if w > 0 {
		a.sidebarShown = max(min(a.sidebarWidth, w-minChatWidth), minSidebarWidth)
	}
	if a.sidebarAsked {
		a.sidebarAsked = false
		a.makeRoomForSidebar()
	}
	target := float32(0)
	if a.sidebarVisible() {
		target = 1
	}
	if a.sidebarJump {
		a.sidebarOpen = root.Jump("sidebar", target)
		a.sidebarJump = false
	} else {
		a.sidebarOpen = root.AnimateTo("sidebar", target, sidebarSlide)
	}
	// Of this frame's sidebar, so that what lays itself out beside it, as
	// the header, fits the room it has in this frame.
	if w > 0 {
		a.roomBeside = w - a.sidebarShown*a.sidebarOpen
	}
	root.Children(func() {
		a.sidebarFrame(c)
		// The pages paint their own backgrounds, under their headers,
		// which show the window's vibrancy as the sidebar does.
		// The bars' tint, as the sidebar's: the headers are clear over it,
		// and it shows around the content's rounded corner.
		main := a.chrome(ui.Box(c).Grow(1).Shrink(1))
		main.Children(func() {
			ui.Column(c).Fill().Children(func() { a.pages(c) })
		})
	})
	a.commandPalette(c)
	a.deleteAlert(c)
	a.removeAlert(c)
	a.wizardDialog(c)
	a.managerDialog(c)
	for _, fn := range a.pluginLater {
		fn(c)
	}
	a.pluginLater = nil
	a.toasts(c)
	a.syncPlaces()
	a.modal, a.modalNow = a.modalNow, false
}

func (a *app) pages(c *ui.Context) {
	a.router.View(c, func(r *ui.Route) {
		switch {
		case r.Match("/settings/{section...}"):
			r.Title("Settings")
			a.settingsPage(c, r)
		case r.Match("/plugins/{plugin}/{page}"):
			a.pluginsPage(c, r)
		default:
			r.Title("Chat")
			a.chatPage(c)
		}
	}).Grow(1)
	if a.router.Path() != "/settings/machine" {
		a.minted = minted{}
	}
}

func (a *app) shortcuts(c *ui.Context) {
	if c.Shortcut(ui.Cmd, ui.KeyK) {
		a.openCommandPalette()
	}
	if c.Shortcut(ui.Cmd, ui.KeyF) && a.router.Path() == "/" && !a.terminalFocused {
		a.openFind()
	}
	if c.Shortcut(ui.Cmd, ui.KeyN) {
		a.newThread()
		a.dockJump = true // keyboard actions don't animate
	}
	// Keyboard actions don't animate.
	if c.Shortcut(ui.Cmd, ui.KeyB) {
		a.toggleSidebar(true)
	}
	if c.Shortcut(ui.Cmd, ui.KeyD) {
		a.showDiff, a.panelsJump = !a.showDiff, true
	}
	if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyP) {
		a.togglePreview()
	}
	if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyL) {
		a.toggleLightDark()
	}
	if c.Shortcut(ui.Cmd, ui.KeyJ) {
		a.showTerminal, a.panelsJump = !a.showTerminal, true
	}
	if c.Shortcut(ui.Cmd, ui.KeyComma) {
		a.router.Push("/settings/general")
	}
	a.pluginShortcuts(c)
	a.browserShortcuts(c)
}

// toasts draws the window's toasts, frosted, in the bottom right corner.
func (a *app) toasts(c *ui.Context) {
	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.Padding(20).AlignItems(ui.End).Justify(ui.End).Gap(8)
		for i, t := range toasts {
			toast := a.toast(c, i, t)
			a.frosted(c, toast.Root.Row().Gap(10).Padding(10, 10, 10, 14).Radius(14).MinWidth(260).AlignItems(ui.Center))
			// In and out the same way, from below, as Sonner's.
			toast.Root.Transition(ui.ElementTransition{
				Duration: 400 * time.Millisecond,
				Ease:     ease,
				Enter:    &ui.Motion{Y: 24},
				Exit:     &ui.Motion{Y: 24},
			})
			toast.Root.Children(func() {
				icon, col := icCheck, palette.green
				if t.Type == "info" {
					icon, col = icSparkles, palette.accent
				}
				ui.Icon(c, icon).FontSize(15).TextColor(col)
				ui.Column(c).Grow(1).Gap(1).Children(func() {
					ui.Text(c, t.Title).FontWeight(500)
					if t.Description != "" {
						ui.Text(c, t.Description).FontSize(11.5).TextColor(palette.muted)
					}
				})
				toast.CloseButton().Label("Close").Padding(4).Radius(6).TextColor(palette.muted).Children(func() {
					ui.Icon(c, icX).FontSize(12)
				})
			})
		}
	})
}

func main() {
	// The agents of the GUI's own engine start this binary as glitched mcp.
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		if err := mcp.Main(context.Background(), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "glitched:", err)
			os.Exit(1)
		}
		return
	}
	// Claude Code runs the app itself as its browser's MCP server
	// (daemon.Config.WithAgents), with no window.
	if served, err := serveBrowserMCP(os.Args[1:], os.Stdin, os.Stdout); served {
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	// Background service mode (glitched/Glitched serve -dir DIR).
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		if err := serveHeadless(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "glitched:", err)
			if errors.Is(err, daemon.ErrLocked) {
				os.Exit(3)
			}
			os.Exit(1)
		}
		return
	}
	var a *app
	// What's posted before the window exists, as a plugin's timer can,
	// waits for it.
	var early windowQueue
	a = newApp(stateDir(), (*daemon.Config).WithAgents, nil, func(fn func()) {
		early.post(func(w *mygo.Window) {
			w.Update(func() {
				fn()
				// The quick ask panel shows the projects too.
				if a.quick.panel != nil {
					a.quick.panel.Invalidate()
				}
			})
		})
	})
	// Off the main thread, RunOnMain queues, to run once the main thread's
	// done with what it's on.
	a.nextTurn = func(f func()) { go mygo.RunOnMain(f) }
	mygo.App.OnBeforeQuit(a.beforeQuit)
	mygo.App.WhenReady(func() {
		a.installMenu()
		mygo.App.OnNotificationClick(a.onNotificationClick)
		// The full-screen UI's material, two steps clearer than the menu's:
		// about half the desktop shows through it in dark, 40% in light.
		// On macOS 26, Liquid Glass, in the theme's appearance and tint
		// from the first frame.
		material, tint := mygo.VibrancyFullScreenUI, ""
		if a.nativeGlass = systemHasLiquidGlass(); a.nativeGlass {
			material = mygo.VibrancyGlass
			a.setAppearance = mygo.Theme.SetSource
			// A plugin's theme settings.json chose, as the first frame
			// would take it.
			a.readThemes()
			a.syncAppearance()
			palette = a.themeFor(a.settings.theme, mygo.Theme.IsDark()).colors
			if a.settings.glass {
				tint = tintHex(a.glassTint())
			}
			a.appliedTint = tint
		}
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "Glitched",
			Width:     1320,
			Height:    860,
			MinWidth:  760,
			MinHeight: 480,
			StateKey:  "main",
			// The title bar is the view's, 52 DIPs as its header, the
			// traffic lights inset to sit in its middle (macOS); elsewhere
			// the window controls fill or center in a bar that high.
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TitleBarHeight:       headerHeight,
			TrafficLightPosition: &mygo.Point{X: 20, Y: (headerHeight - 12) / 2},
			Vibrancy:             material,
			VibrancyTint:         tint,
			Content:              ui.View(a.view),
		})
		if a.nativeGlass {
			// Set once the window is, which a frame may come before.
			a.setTint = func(s string) {
				if err := a.win.SetVibrancyTint(s); err != nil {
					log.Print(err)
				}
			}
		}
		early.ready(a.win)
		a.notify = showNotification
		// The wind's glyph atlases are drawn between the window's frames.
		a.wind.SetLater(a.win.Update)
		// The browser's pages are the system's web views of the window.
		a.browser.open = sysweb.Opener(a.win)
		a.setUpQuickAsk()
		// The terminals' shells hang up as the window closes, not as it
		// hides (macOS).
		a.win.OnClosed(a.closeShells)
		a.setUpWindowClose()
		a.setUpCaption()
		// Coming back to the window reads the thread the chat shows.
		a.win.OnFocus(a.win.Invalidate)
		if err := a.backend.Start(); err != nil {
			log.Print(err)
		}
		// The language plugins read, set here, on the main thread, and as
		// it changes, before any plugin wakes on its timers.
		a.plugins.SetLanguage(mygo.App.Locale())
		mygo.App.OnLocaleChanged(a.plugins.SetLanguage)
		a.plugins.Start()
		// A plugin reloads as its files are saved, keeping its pages' state.
		a.stopWatch = a.plugins.Watch(250 * time.Millisecond)
		// Agents' runs reach the browser on its socket in the state
		// directory.
		a.serveAgents()
	})
	// An engine embedded here stops with the app, which lets the CLI's
	// next one take the state directory.
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		// What the last frame didn't save yet, the next start keeps too.
		a.saveSettings()
		a.settingsOut.wait()
		if a.stopAgents != nil {
			a.stopAgents()
		}
		if err := a.backend.Close(); err != nil {
			log.Print(err)
		}
		a.stopWatch()
		a.plugins.Close()
		if a.services != nil {
			a.services.Close()
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func matches(s, q string) bool {
	return q == "" || strings.Contains(strings.ToLower(s), strings.ToLower(q))
}

// chrome is the look of the window's bars, the sidebar's and, behind
// the pages and their clear headers, the right side's: the window's
// vibrancy, clear over Liquid Glass, which takes the tint itself
// (syncTint), else tinted with the background by as much as the setting
// leaves; or the background where there is none.
func (a *app) chrome(e ui.Element) ui.Element {
	switch {
	case a.vibrant && a.nativeGlass:
		return e.Background(ui.Transparent)
	case a.vibrant:
		return e.Background(a.glassTint())
	}
	return e.Background(palette.sidebar) // the sidebar's, to be one bar with it
}

// contentCard is a page's content under the bar of glass: on the
// background, edged with a hairline, its top left corner rounded where it
// meets the sidebar, square once the sidebar has slid away and it meets
// the window's edge. The hairline is one border all round, which follows
// the rounded corner (borders of differing sides draw straight), pushed
// out a DIP on the right and at the bottom, where it leaves the window or
// lies on the line of the panel or the terminal beside it.
func (a *app) contentCard(e ui.Element) ui.Element {
	r := 16 * a.sidebarOpen
	left := float32(0)
	if a.sidebarOpen == 0 {
		left = -1 // against the window's edge: no line there either
	}
	return e.Background(palette.bg).Radius(r, 0, 0, 0).Border(1, palette.border).
		Margin(0, -1, -1, left).Clip()
}

// contentInner is the width inside the content card when the chat has
// w: its right edge tucked under the window's, and its left too while the
// sidebar is shut, less its border.
func (a *app) contentInner(w float32) float32 {
	if a.sidebarOpen == 0 {
		w++
	}
	return w + 1 - 2
}

// glassTint is the tint over the window's bars, and the panels when they
// take it: the app's background by as much as the Glass tint setting
// leaves, clear at Clear.
func (a *app) glassTint() ui.Color {
	return palette.bg.Alpha(float32(1 - a.settings.vibrancy))
}

func serveHeadless(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dir := fs.String("dir", stateDir(), "state directory")
	waitLock := fs.Bool("wait-lock", false, "while another engine holds the lock, wait for it to let go instead of exiting")
	if err := fs.Parse(args); err != nil {
		return err
	}
	config := func() (daemon.Config, error) {
		cfg, err := daemon.Defaults(*dir)
		if err == nil {
			cfg.WithAgents()
		}
		return cfg, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := daemon.StartWhenFree
	if !*waitLock {
		start = daemon.StartNow
	}
	d, err := start(ctx, config)
	if err != nil {
		return err
	}
	return d.Wait()
}

// windowQueue holds what's posted to the window until it exists.
type windowQueue struct {
	mu    sync.Mutex
	win   *mygo.Window
	queue []func(*mygo.Window)
}

func (q *windowQueue) post(fn func(*mygo.Window)) {
	q.mu.Lock()
	w := q.win
	if w == nil {
		q.queue = append(q.queue, fn)
	}
	q.mu.Unlock()
	if w != nil {
		fn(w)
	}
}

// ready runs what waited, now that the window exists.
func (q *windowQueue) ready(w *mygo.Window) {
	// Under the lock, so that nothing posted meanwhile runs ahead of what
	// waited: each queues its update on the window and returns.
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, fn := range q.queue {
		fn(w)
	}
	q.queue, q.win = nil, w
}
