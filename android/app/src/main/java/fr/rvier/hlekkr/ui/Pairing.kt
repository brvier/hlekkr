package fr.rvier.hlekkr.ui

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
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
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.core.net.toUri
import fr.rvier.hlekkr.CoreHolder
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject
import java.time.Duration
import java.time.OffsetDateTime

// Pairing (SPEC.md §5). A person "adds a device": either this phone scans
// the code another device shows, or it shows one for another device to scan.

/** "pair" or "join" for one of this app's codes, else null. */
private fun codeKind(code: String): String? {
    val u = runCatching { code.trim().toUri() }.getOrNull() ?: return null
    if (u.scheme != CoreHolder.brand.optString("urlScheme")) return null
    return u.host?.takeIf { it == "pair" || it == "join" }
}

/** The start of the ID of the device that made a code, as the CLI shows it: "PD4E-X3". */
private fun codeDevice(code: String): String {
    val id = runCatching { code.trim().toUri().getQueryParameter("id") }.getOrNull().orEmpty()
    return if (id.length >= 6) id.take(4) + "-" + id.substring(4, 6) else id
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
fun ScanScreen(nav: Nav) {
    var notOurs by remember { mutableStateOf(false) }
    var typing by remember { mutableStateOf(false) }
    var text by remember { mutableStateOf("") }
    val brand = CoreHolder.brand
    Page(stringResource(R.string.scan_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            WithCamera {
                QrScanner({ code ->
                    if (codeKind(code) != null) nav.replace("joining/${code.trim()}") else notOurs = true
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
                    isError = text.isNotBlank() && codeKind(text) == null,
                    supportingText = if (text.isNotBlank() && codeKind(text) == null) {
                        { Text(stringResource(R.string.scan_not_ours, brand.optString("displayName"))) }
                    } else null,
                )
                Button(
                    enabled = codeKind(text) != null,
                    onClick = { nav.replace("joining/${text.trim()}") },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.next)) }
            }
        }
    }
}

/**
 * Uses a code: joins the group of the device that showed a "pair" code, or
 * adds the device that showed a "join" code. A link opened from elsewhere
 * asks first; a code just scanned starts at once ([start]).
 */
@Composable
fun JoinScreen(core: Core, code: String, nav: Nav, start: Boolean) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val kind = codeKind(code)
    val who = codeDevice(code)
    // The phase: "ask", "working", "done", "failed".
    var phase by remember { mutableStateOf(if (start && kind == "pair") "working" else "ask") }
    var result by remember { mutableStateOf<JSONObject?>(null) }
    var error by remember { mutableStateOf<Throwable?>(null) }
    var attempt by remember { mutableIntStateOf(0) }
    var trust by remember { mutableStateOf("trusted") }
    var shared by remember { mutableStateOf(setOf<String>()) }
    LaunchedEffect(phase, attempt) {
        if (phase != "working") return@LaunchedEffect
        runCatching {
            val body = JSONObject().put("payload", code.trim())
            if (kind == "join") body.put("trust", trust).put("folders", JSONArray(shared.toList()))
            JSONObject(core.api("POST", "/pairing/use", body))
        }.onSuccess { result = it; phase = "done" }.onFailure { error = it; phase = "failed" }
    }
    val title = stringResource(if (kind == "join") R.string.adopt_title else R.string.join_title)
    Page(title, onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            when {
                kind == null -> Outcome(Glyphs.Error, Tone.BAD, stringResource(R.string.err_payload), null)
                phase == "ask" && kind == "pair" -> {
                    Outcome(Glyphs.Devices, Tone.GOOD, stringResource(R.string.join_ask, who), stringResource(R.string.join_ask_text))
                    Button(onClick = { phase = "working" }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.join)) }
                }
                phase == "ask" -> {
                    Outcome(Glyphs.Devices, Tone.GOOD, stringResource(R.string.adopt_ask, who), stringResource(R.string.adopt_ask_text))
                    GrantChoices(core, trust, { trust = it }, shared, { shared = it })
                    Button(onClick = { phase = "working" }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.adopt)) }
                }
                phase == "working" -> {
                    Column(
                        Modifier.fillMaxWidth().padding(vertical = 48.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(16.dp),
                    ) {
                        CircularProgressIndicator(Modifier.size(56.dp))
                        Text(stringResource(R.string.joining, who), style = MaterialTheme.typography.titleLarge, textAlign = TextAlign.Center)
                        Text(stringResource(R.string.joining_text), style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center)
                    }
                }
                phase == "done" -> {
                    val r = result!!
                    val name = r.optString("name").ifEmpty { who }
                    val line = when {
                        r.optBoolean("already") -> stringResource(R.string.paired_already)
                        kind == "join" -> stringResource(R.string.adopted_text, label("trust_", r.optString("trust")))
                        else -> stringResource(R.string.paired_text, label("trust_", r.optString("selfTrust")))
                    }
                    Outcome(Glyphs.Check, Tone.GOOD, stringResource(R.string.paired_with, name), line)
                    if (kind == "pair") OfferedBy(core, r.optString("device"), nav)
                    Button(onClick = { nav.home() }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                }
                else -> {
                    val e = error
                    Outcome(Glyphs.Error, Tone.BAD, stringResource(R.string.pair_failed),
                        e?.let { friendly(ctx, it) })
                    e?.message?.let {
                        Text(it, style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace,
                            color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    Button(onClick = { scope.launch { phase = "working"; attempt++ } }, Modifier.fillMaxWidth()) {
                        Text(stringResource(R.string.retry))
                    }
                    OutlinedButton(onClick = { nav.replace("scan") }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.scan_again)) }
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
private fun OfferedBy(core: Core, device: String, nav: Nav) {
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
                trailing = { Button(onClick = { nav.replace("accept/$id") }) { Text(stringResource(R.string.accept)) } },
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
fun ShowCodeScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    var offer by remember { mutableStateOf<JSONObject?>(null) }
    var trust by remember { mutableStateOf("trusted") }
    var shared by remember { mutableStateOf(setOf<String>()) }
    var paired by remember { mutableStateOf<String?>(null) }
    val copied = stringResource(R.string.copied)
    // The code is single-use and short-lived: cancelled when leaving.
    DisposableEffect(Unit) {
        // The screen's coroutines end with it: a thread of its own cancels the code.
        onDispose { if (offer != null && paired == null) Thread {
            try {
                core.call("DELETE", "/pairing", "")
            } catch (_: Exception) {
                // the code expires by itself
            }
        }.start() }
    }
    LaunchedEffect(offer) {
        if (offer == null) return@LaunchedEffect
        CoreHolder.events.collect { e ->
            if (e.optString("type") == "device-paired") paired = e.optString("name").ifEmpty { e.optString("device").take(7) }
        }
    }
    Page(stringResource(R.string.add_show), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            val o = offer
            when {
                paired != null -> {
                    Outcome(Glyphs.Check, Tone.GOOD, stringResource(R.string.code_used, paired!!), stringResource(R.string.code_used_text))
                    Button(onClick = { nav.home() }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                }
                o == null -> {
                    Text(stringResource(R.string.show_intro), style = MaterialTheme.typography.bodyLarge)
                    GrantChoices(core, trust, { trust = it }, shared, { shared = it })
                    Button(onClick = {
                        scope.launch {
                            runCatching {
                                JSONObject(core.api("POST", "/pairing", JSONObject().put("kind", "pair").put("trust", trust)
                                    .put("folders", JSONArray(shared.toList()))))
                            }.onSuccess { offer = it }.onFailure { chrome.say(friendly(ctx, it)) }
                        }
                    }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.pair_show)) }
                }
                else -> ShownCode(o, onCopy = {
                    copySecret(ctx, o.optString("payload"))
                    chrome.say(copied)
                }, onAgain = { offer = null })
            }
        }
    }
}

/** The code, large, on a bright screen, with the time it has left. */
@Composable
private fun ColumnScope.ShownCode(o: JSONObject, onCopy: () -> Unit, onAgain: () -> Unit) {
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
        stringResource(R.string.code_text),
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
fun copySecret(ctx: android.content.Context, text: String) {
    val clip = ClipData.newPlainText("", text)
    if (Build.VERSION.SDK_INT >= 33) {
        clip.description.extras = PersistableBundle().apply { putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true) }
    }
    ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(clip)
}
