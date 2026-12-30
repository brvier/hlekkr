package fr.rvier.hlekkr.ui

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.os.Build
import android.os.PersistableBundle
import android.view.WindowManager
import androidx.activity.compose.LocalActivity
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.CoreHolder
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.core.mobile.Mobile
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject
import java.time.Duration
import java.time.OffsetDateTime

// Pairing (SPEC.md §5). A person "adds a device": either this phone scans
// the code another device shows, or it shows one for another device to scan.

/** A pairing code: its [kind], "pair" or "join", and the start of the ID of the [device] that made it. */
class Code(val text: String, val kind: String, val device: String)

/** Reads a code that was scanned, typed or received in a link; null for any other text. */
fun pairingCode(text: String): Code? =
    try {
        val c = JSONObject(Mobile.pairingCode(text))
        Code(text.trim(), c.getString("kind"), c.getString("device"))
    } catch (e: Exception) {
        null
    }

/** The use of a code, kept by its screen; it goes on, once, even if the screen is left. */
class Join(val code: Code) : AutoCloseable {
    enum class Phase { ASK, WORKING, DONE, FAILED }

    var phase by mutableStateOf(Phase.ASK)
        private set
    var result: JSONObject? = null
        private set
    var error: Throwable? = null
        private set
    var trust by mutableStateOf("trusted")
    var shared by mutableStateOf(setOf<String>())
    private var left = false

    /** The name of the other device, known once it has answered. */
    val name: String get() = result?.optString("name").orEmpty().ifEmpty { code.device }

    fun use(core: Core, chrome: Chrome) {
        if (phase == Phase.WORKING || phase == Phase.DONE) return
        phase = Phase.WORKING
        actions.launch {
            val body = JSONObject().put("payload", code.text)
            if (code.kind == "join") body.put("trust", trust).put("folders", JSONArray(shared.toList()))
            // How it ended is said when the screen is no longer there to show it.
            attempt { JSONObject(core.api("POST", "/pairing/use", body)) }.onSuccess {
                result = it
                phase = Phase.DONE
                if (left) chrome.say(chrome.text(R.string.paired_with, name))
            }.onFailure {
                error = it
                phase = Phase.FAILED
                if (left) chrome.say(chrome.text(R.string.pair_failed_why, chrome.words(it)))
            }
        }
    }

    override fun close() {
        left = true
    }
}

/**
 * A code this phone shows, kept by its screen. It is single-use and
 * short-lived, and cancelled when the screen is left.
 */
class ShownCode(private val core: Core) : AutoCloseable {
    var trust by mutableStateOf("trusted")
    var shared by mutableStateOf(setOf<String>())
    var busy by mutableStateOf(false)
        private set
    var offer by mutableStateOf<JSONObject?>(null)
        private set

    /** The name of the device that used the code. */
    var paired by mutableStateOf<String?>(null)
        private set
    private var left = false
    private val listening = actions.launch {
        CoreHolder.events.collect { e ->
            if (offer != null && e.optString("type") == "device-paired") {
                paired = e.optString("name").ifEmpty { e.optString("device").take(7) }
            }
        }
    }

    fun make(chrome: Chrome) {
        if (busy) return
        busy = true
        actions.launch {
            val body = JSONObject().put("kind", "pair").put("trust", trust).put("folders", JSONArray(shared.toList()))
            attempt { JSONObject(core.api("POST", "/pairing", body)) }
                .onSuccess { offer = it; if (left) cancel() }
                .onFailure { chrome.say(chrome.words(it)) }
            busy = false
        }
    }

    /** Back to the choices, to make another code. */
    fun again() {
        offer = null
    }

    private suspend fun cancel() {
        attempt { core.api("DELETE", "/pairing") } // if it fails, the code expires by itself
    }

    override fun close() {
        left = true
        listening.cancel()
        if (offer != null && paired == null) actions.launch { cancel() }
    }
}

@Composable
fun AddDeviceScreen(nav: Nav) {
    Page(stringResource(R.string.add_device), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(stringResource(R.string.add_intro), style = MaterialTheme.typography.bodyLarge)
            Group {
                Item(
                    stringResource(R.string.add_scan),
                    stringResource(R.string.add_scan_text),
                    icon = { Badge(Glyphs.Scan, Tone.GOOD, 48) },
                    onClick = { nav.open("scan") },
                )
            }
            Group {
                Item(
                    stringResource(R.string.add_show),
                    stringResource(R.string.add_show_text),
                    icon = { Badge(Glyphs.Code, Tone.IDLE, 48) },
                    onClick = { nav.open("show-code") },
                )
            }
        }
    }
}

@Composable
fun ScanScreen(core: Core, screen: Screen, nav: Nav) {
    val chrome = LocalChrome.current
    var notOurs by rememberSaveable { mutableStateOf(false) }
    var typing by rememberSaveable { mutableStateOf(false) }
    var text by screen.hold { mutableStateOf("") }
    val typed = remember(text) { pairingCode(text) }
    val brand = CoreHolder.brand
    // A code to join a group is used at once: scanning or typing it was the
    // choice. One that adds a device asks what to entrust to it.
    val use = { code: Code ->
        if (nav.isOpen(screen)) {
            val join = Join(code)
            nav.replace(screen, "join", join)
            if (code.kind == "pair") join.use(core, chrome)
        }
    }
    Page(stringResource(R.string.scan_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            WithCamera {
                QrScanner({ read ->
                    val code = pairingCode(read)
                    if (code != null) use(code) else notOurs = true
                }, Modifier.fillMaxWidth())
                Text(
                    stringResource(if (notOurs) R.string.scan_not_ours else R.string.scan_hint, brand.optString("displayName")),
                    style = MaterialTheme.typography.titleMedium,
                    textAlign = TextAlign.Center,
                    color = if (notOurs) Tone.ATTENTION.color() else MaterialTheme.colorScheme.onSurface,
                )
            }
            Text(
                stringResource(R.string.scan_where, brand.optString("displayName"), brand.optString("cli")),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                textAlign = TextAlign.Center,
            )
            if (!typing) {
                TextButton(onClick = { typing = true }) {
                    Icon(Glyphs.Paste, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(stringResource(R.string.scan_type))
                }
            } else {
                OutlinedTextField(
                    text, { text = it }, Modifier.fillMaxWidth(),
                    label = { Text(stringResource(R.string.pair_paste)) },
                    isError = text.isNotBlank() && typed == null,
                    supportingText = if (text.isNotBlank() && typed == null) {
                        { Text(stringResource(R.string.scan_not_ours, brand.optString("displayName"))) }
                    } else null,
                )
                Button(enabled = typed != null, onClick = { typed?.let(use) }, modifier = Modifier.fillMaxWidth()) {
                    Text(stringResource(R.string.next))
                }
            }
        }
    }
}

/**
 * Uses a code: joins the group of the device that showed a "pair" code, or
 * adds the device that showed a "join" code. A link opened from elsewhere
 * asks first; a "pair" code just scanned is already in use.
 */
@Composable
fun JoinScreen(core: Core, screen: Screen, nav: Nav) {
    val chrome = LocalChrome.current
    val join = screen.held as Join
    val code = join.code
    val adopting = code.kind == "join"
    val use = { join.use(core, chrome) }
    Page(stringResource(if (adopting) R.string.adopt_title else R.string.join_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            when (join.phase) {
                Join.Phase.ASK -> {
                    if (adopting) {
                        Outcome(Glyphs.Devices, Tone.GOOD, stringResource(R.string.adopt_ask, code.device), stringResource(R.string.adopt_ask_text))
                        GrantChoices(core, join.trust, { join.trust = it }, join.shared, { join.shared = it })
                    } else {
                        Outcome(Glyphs.Devices, Tone.GOOD, stringResource(R.string.join_ask, code.device), stringResource(R.string.join_ask_text))
                    }
                    Button(onClick = use, Modifier.fillMaxWidth()) { Text(stringResource(if (adopting) R.string.adopt else R.string.join)) }
                }
                Join.Phase.WORKING -> {
                    Column(
                        Modifier.fillMaxWidth().padding(vertical = 48.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(16.dp),
                    ) {
                        CircularProgressIndicator(Modifier.size(56.dp))
                        Text(stringResource(R.string.joining, code.device), style = MaterialTheme.typography.titleLarge, textAlign = TextAlign.Center)
                        Text(stringResource(R.string.joining_text), style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center)
                    }
                }
                Join.Phase.DONE -> {
                    val r = join.result!!
                    val line = when {
                        r.optBoolean("already") -> stringResource(R.string.paired_already)
                        adopting -> stringResource(R.string.adopted_text, label("trust_", r.optString("trust")))
                        else -> stringResource(R.string.paired_text, label("trust_", r.optString("selfTrust")))
                    }
                    Outcome(Glyphs.Check, Tone.GOOD, stringResource(R.string.paired_with, join.name), line)
                    if (!adopting) OfferedBy(core, r.optString("device")) { nav.replace(screen, "accept/$it") }
                    Button(onClick = nav::goHome, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                }
                Join.Phase.FAILED -> {
                    val e = join.error!!
                    Outcome(Glyphs.Error, Tone.BAD, stringResource(R.string.pair_failed), chrome.words(e))
                    e.message?.let {
                        Text(it, style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace,
                            color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    Button(onClick = use, Modifier.fillMaxWidth()) { Text(stringResource(R.string.retry)) }
                    OutlinedButton(onClick = { nav.replace(screen, "scan") }, Modifier.fillMaxWidth()) {
                        Text(stringResource(R.string.scan_again))
                    }
                }
            }
        }
    }
}

/** A large icon, a title and a sentence: the outcome of a step. */
@Composable
private fun Outcome(icon: androidx.compose.ui.graphics.vector.ImageVector, tone: Tone, title: String, text: String?) {
    Column(
        Modifier.fillMaxWidth().padding(top = 24.dp, bottom = 8.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Badge(icon, tone, 72)
        Text(title, style = MaterialTheme.typography.headlineSmall, textAlign = TextAlign.Center)
        if (text != null) {
            Text(text, style = MaterialTheme.typography.bodyLarge, textAlign = TextAlign.Center,
                color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

/** The folders a newly paired device offers, to accept at once. */
@Composable
private fun OfferedBy(core: Core, device: String, onAccept: (String) -> Unit) {
    val offered = polled(every = 1500) {
        JSONObject(core.api("GET", "/status")).optJSONArray("offered")?.objects().orEmpty()
            .filter { it.optString("device") == device }
    }.orEmpty()
    if (offered.isEmpty()) return
    Group(stringResource(R.string.offered_title)) {
        offered.forEach { o ->
            val id = o.optString("id")
            Item(
                o.optString("label").ifEmpty { id },
                null,
                icon = { Badge(Glyphs.Folder, Tone.GOOD) },
                trailing = { Button(onClick = { onAccept(id) }) { Text(stringResource(R.string.accept)) } },
            )
        }
    }
}

/** What the new device gets: trusted or untrusted, and which folders. */
@Composable
private fun GrantChoices(
    core: Core,
    trust: String, onTrust: (String) -> Unit,
    shared: Set<String>, onShared: (Set<String>) -> Unit,
) {
    val folders = polled(every = 5000) { JSONArray(core.api("GET", "/folders")).objects() }
    SectionTitle(stringResource(R.string.grant_trust))
    val options = listOf("trusted", "untrusted")
    SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
        options.forEachIndexed { i, t ->
            SegmentedButton(
                selected = trust == t,
                onClick = { onTrust(t) },
                shape = SegmentedButtonDefaults.itemShape(i, options.size),
            ) { Text(stringResource(if (t == "trusted") R.string.trust_trusted_short else R.string.trust_untrusted_short)) }
        }
    }
    Text(
        stringResource(if (trust == "trusted") R.string.grant_trusted_text else R.string.grant_untrusted_text),
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    val own = folders.orEmpty().filter { it.optString("type") != "vault" }
    if (own.isNotEmpty()) {
        Group(stringResource(R.string.grant_folders)) {
            own.forEach { f ->
                val id = f.optString("id")
                Item(
                    f.optString("label").ifEmpty { id },
                    prettyPath(f.optString("path")),
                    onClick = { onShared(if (id in shared) shared - id else shared + id) },
                    trailing = { Checkbox(checked = id in shared, onCheckedChange = null) },
                )
            }
        }
    }
}

@Composable
fun ShowCodeScreen(core: Core, screen: Screen, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val code = screen.hold { ShownCode(core) }
    val copied = stringResource(R.string.copied)
    Page(stringResource(R.string.add_show), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            val paired = code.paired
            val offer = code.offer
            when {
                paired != null -> {
                    Outcome(Glyphs.Check, Tone.GOOD, stringResource(R.string.code_used, paired), stringResource(R.string.code_used_text))
                    Button(onClick = nav::goHome, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                }
                offer == null -> {
                    Text(stringResource(R.string.show_intro), style = MaterialTheme.typography.bodyLarge)
                    GrantChoices(core, code.trust, { code.trust = it }, code.shared, { code.shared = it })
                    Button(enabled = !code.busy, modifier = Modifier.fillMaxWidth(), onClick = { code.make(chrome) }) {
                        Text(stringResource(R.string.pair_show))
                    }
                }
                else -> Offer(offer, onCopy = {
                    copySecret(ctx, offer.optString("payload"))
                    chrome.say(copied)
                }, onAgain = code::again)
            }
        }
    }
}

/** The code, large, on a bright screen, with the time it has left. */
@Composable
private fun ColumnScope.Offer(o: JSONObject, onCopy: () -> Unit, onAgain: () -> Unit) {
    val activity = LocalActivity.current
    DisposableEffect(Unit) {
        // Full brightness while the code is shown: a camera reads it better.
        val w = activity?.window
        val before = w?.attributes?.screenBrightness
        w?.attributes = w.attributes.apply { screenBrightness = WindowManager.LayoutParams.BRIGHTNESS_OVERRIDE_FULL }
        onDispose { if (w != null && before != null) w.attributes = w.attributes.apply { screenBrightness = before } }
    }
    val expires = remember(o) { runCatching { OffsetDateTime.parse(o.optString("expires")) }.getOrNull() }
    var left by remember { mutableStateOf(Duration.ZERO) }
    LaunchedEffect(expires) {
        while (expires != null) {
            left = Duration.between(OffsetDateTime.now(), expires).coerceAtLeast(Duration.ZERO)
            if (left.isZero) break
            delay(1000)
        }
    }
    o.optJSONObject("qr")?.optJSONArray("rows")?.let {
        QrCode(it, stringResource(R.string.code_description), Modifier.fillMaxWidth())
    }
    Text(
        if (left.isZero) stringResource(R.string.code_expired)
        else stringResource(R.string.code_left, "%d:%02d".format(left.toMinutes(), left.seconds % 60)),
        style = MaterialTheme.typography.titleMedium,
        modifier = Modifier.align(Alignment.CenterHorizontally),
        color = if (left.isZero) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurface,
    )
    Text(
        stringResource(R.string.code_text, CoreHolder.brand.optString("cli")),
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
        modifier = Modifier.fillMaxWidth(),
    )
    if (left.isZero) {
        Button(onClick = onAgain, Modifier.fillMaxWidth()) { Text(stringResource(R.string.code_new)) }
    } else {
        OutlinedButton(onClick = onCopy, Modifier.fillMaxWidth()) {
            Icon(Glyphs.Copy, null, Modifier.size(18.dp))
            Spacer(Modifier.size(8.dp))
            Text(stringResource(R.string.copy_link))
        }
    }
}

/** Copies a secret: marked sensitive, so that Android does not preview it. */
fun copySecret(ctx: Context, text: String) {
    val clip = ClipData.newPlainText("", text)
    if (Build.VERSION.SDK_INT >= 33) {
        clip.description.extras = PersistableBundle().apply { putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true) }
    }
    ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(clip)
}
