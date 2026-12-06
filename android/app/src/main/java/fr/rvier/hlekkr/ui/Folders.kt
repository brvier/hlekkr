package fr.rvier.hlekkr.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.time.OffsetDateTime
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/** What a folder's state means to the person. */
fun folderTone(f: JSONObject): Tone {
    val problems = (f.optJSONArray("errors")?.length() ?: 0) + (f.optJSONArray("conflicts")?.length() ?: 0)
    return when {
        f.optString("state") == "error" || problems > 0 -> Tone.BAD
        f.optBoolean("paused") -> Tone.IDLE
        f.optBoolean("waitingNetwork") || (f.optInt("pendingDeletions") > 0) -> Tone.ATTENTION
        f.optString("state") in setOf("scanning", "syncing") || f.optInt("needFiles") + f.optInt("needDeletions") > 0 -> Tone.BUSY
        else -> Tone.GOOD
    }
}

/** A folder's state in a few words: the most pressing thing first. */
@Composable
fun folderState(f: JSONObject): String {
    val errors = f.optJSONArray("errors")?.length() ?: 0
    val conflicts = f.optJSONArray("conflicts")?.length() ?: 0
    val need = f.optInt("needFiles") + f.optInt("needDeletions")
    return when {
        errors + conflicts > 0 -> listOfNotNull(
            if (errors > 0) pluralStringResource(R.plurals.files_in_error, errors, errors) else null,
            if (conflicts > 0) pluralStringResource(R.plurals.conflicts, conflicts, conflicts) else null,
        ).joinToString(", ")
        f.optBoolean("paused") -> stringResource(R.string.folder_paused)
        f.optBoolean("waitingNetwork") -> stringResource(R.string.waiting_wifi)
        need > 0 -> pluralStringResource(R.plurals.to_receive, need, need)
        else -> label("folder_state_", f.optString("state"))
    }
}

@Composable
private fun folderIcon(f: JSONObject) = when {
    f.optString("path") == cameraDir -> Glyphs.Camera
    f.optString("type") == "vault" -> Glyphs.Lock
    else -> Glyphs.Folder
}

@Composable
fun FoldersScreen(core: Core, nav: Nav) {
    val folders = polled { JSONArray(core.api("GET", "/folders")).objects() }
    val status = polled(every = 5000) { JSONObject(core.api("GET", "/status")) }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    Page(
        stringResource(R.string.tab_folders),
        fab = {
            ExtendedFloatingActionButton(
                onClick = { nav.open("new-folder") },
                // The extended button hides its text from accessibility: the icon names it.
                icon = { Icon(Glyphs.Add, stringResource(R.string.folder_new)) },
                text = { Text(stringResource(R.string.folder_new)) },
            )
        },
    ) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (folders == null) return@LazyColumn
            val offered = status?.optJSONArray("offered")?.objects().orEmpty()
            if (offered.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.offered_title)) {
                        offered.forEach { o ->
                            val id = o.optString("id")
                            val by = devices?.firstOrNull { it.optString("id") == o.optString("device") }
                            Item(
                                o.optString("label").ifEmpty { id },
                                stringResource(R.string.offered_by, deviceName(by, o.optString("device"))),
                                icon = { Badge(Glyphs.Folder, Tone.GOOD) },
                                trailing = { Button(onClick = { nav.open("accept/$id") }) { Text(stringResource(R.string.accept)) } },
                            )
                        }
                    }
                }
            }
            val ignored = status?.optJSONArray("ignored")?.objects().orEmpty()
            if (ignored.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.ignored_title)) {
                        ignored.forEach { o ->
                            val id = o.optString("id")
                            val by = devices?.firstOrNull { it.optString("id") == o.optString("device") }
                            Item(
                                o.optString("label").ifEmpty { id },
                                stringResource(R.string.offered_by, deviceName(by, o.optString("device"))),
                                icon = { Badge(Glyphs.Folder, Tone.IDLE) },
                                onClick = { nav.open("accept/$id") },
                            )
                        }
                    }
                }
            }
            if (folders.none { it.optString("path") == cameraDir }) {
                item {
                    Group {
                        Item(
                            stringResource(R.string.camera_title),
                            stringResource(R.string.camera_promo),
                            icon = { Badge(Glyphs.Camera, Tone.GOOD) },
                            onClick = { nav.open("camera") },
                        )
                    }
                }
            }
            item {
                Group(if (folders.isEmpty()) null else stringResource(R.string.folders_synced)) {
                    if (folders.isEmpty()) Note(stringResource(R.string.folders_empty))
                    folders.forEach { f ->
                        val tone = folderTone(f)
                        val type = f.optString("type")
                        val detail = listOfNotNull(
                            folderState(f),
                            if (type != "sendreceive") label("type_", type) else null,
                            f.optInt("localFiles").let { pluralStringResource(R.plurals.folder_files_short, it, it, size(f.optLong("localBytes"))) },
                        ).joinToString(" · ")
                        Item(
                            f.optString("label").ifEmpty { f.optString("id") },
                            detail,
                            icon = { Badge(folderIcon(f), tone) },
                            supportingColor = if (tone == Tone.BAD) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
                            onClick = { nav.open("folder/${f.optString("id")}") },
                        )
                    }
                }
            }
        }
    }
}

/**
 * Backs up the camera folder: send-only; on mobile data, photos go out and
 * files over the size limit (videos) wait for Wi-Fi.
 */
@Composable
fun CameraSetupScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val status = polled { JSONObject(core.api("GET", "/status")) }
    var chosen by remember { mutableStateOf<Set<String>?>(null) }
    var wifiOnly by remember { mutableStateOf(false) }
    var maxSize by remember { mutableLongStateOf(DEFAULT_MOBILE_MAX) }
    var error by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    val folderLabel = stringResource(R.string.camera_label, status?.optString("name").orEmpty())
    // Every trusted device is chosen to begin with.
    if (chosen == null && devices != null) chosen = devices.filter { it.optString("trust") != "untrusted" }.map { it.optString("id") }.toSet()
    Page(stringResource(R.string.camera_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(stringResource(R.string.camera_text, prettyPath(cameraDir)), style = MaterialTheme.typography.bodyLarge)
            Permissions(compact = true, only = setOf("files"))
            if (devices != null && devices.isEmpty()) {
                Group { Note(stringResource(R.string.camera_no_device)) }
                Button(onClick = { nav.replace("add-device") }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.add_device)) }
                return@Column
            }
            Group(stringResource(R.string.camera_to)) {
                devices.orEmpty().forEach { d ->
                    val id = d.optString("id")
                    val on = id in chosen.orEmpty()
                    Item(
                        deviceName(d),
                        label("trust_", d.optString("trust")),
                        onClick = { chosen = if (on) chosen.orEmpty() - id else chosen.orEmpty() + id },
                        trailing = { Checkbox(checked = on, onCheckedChange = null) },
                    )
                }
            }
            Group { NetworkPolicyItem(wifiOnly, maxSize) { w, m -> wifiOnly = w; maxSize = m } }
            ErrorText(error)
            Button(enabled = !busy && chosen.orEmpty().isNotEmpty() && status != null, modifier = Modifier.fillMaxWidth(), onClick = {
                busy = true
                scope.launch {
                    runCatching {
                        val me = status!!.optString("deviceId").replace("-", "").take(7).lowercase()
                        val id = "photos-$me"
                        core.api("POST", "/folders", JSONObject()
                            .put("id", id)
                            .put("label", folderLabel)
                            .put("path", cameraDir)
                            .put("type", "sendonly")
                            .put("network", if (wifiOnly) "wifi-only" else "any")
                            .put("mobileMaxFileSize", if (wifiOnly) 0 else maxSize)
                            .put("devices", JSONArray(chosen.orEmpty().toList())))
                        withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                        id
                    }.onSuccess { nav.replace("folder/$it") }.onFailure { error = friendly(ctx, it) }
                    busy = false
                }
            }) { Text(stringResource(R.string.camera_start)) }
        }
    }
}

/** A short local date and time for an RFC 3339 time from the core. */
private fun date(iso: String): String =
    runCatching {
        OffsetDateTime.parse(iso).atZoneSameInstant(java.time.ZoneId.systemDefault())
            .format(DateTimeFormatter.ofLocalizedDateTime(FormatStyle.SHORT))
    }.getOrDefault(iso)

@Composable
fun FolderScreen(core: Core, id: String, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    var menu by remember { mutableStateOf(false) }
    var removing by remember(id) { mutableStateOf(false) }
    var sharing by remember(id) { mutableStateOf(false) }
    var unsharing by remember(id) { mutableStateOf<String?>(null) }
    var limit by remember(id) { mutableIntStateOf(100) }
    // Bumped after an action, to read the folder again at once.
    var tick by remember(id) { mutableIntStateOf(0) }
    val f = polled(id, tick) { JSONObject(core.api("GET", "/folders/$id")) }
    val backup = polled(id, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/backup")) }.getOrNull() }
    val page = polled(id, limit, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/files?limit=$limit")) }.getOrNull() }
    val conflicts = polled(id, tick, every = 5000) { JSONArray(core.api("GET", "/folders/$id/conflicts")).objects() }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    fun act(done: String? = null, block: suspend () -> Unit) {
        scope.launch {
            runCatching { block() }
                .onSuccess { if (done != null) chrome.say(done) }
                .onFailure { chrome.say(friendly(ctx, it)) }
            tick++
        }
    }
    val paused = f?.optBoolean("paused") == true
    val rescanned = stringResource(R.string.rescan_requested)
    // Read in callbacks, for messages that hold what the core answered.
    val res = LocalResources.current
    Page(
        f?.optString("label")?.ifEmpty { id } ?: id,
        onBack = nav::back,
        actions = {
            IconButton(onClick = { act(rescanned) { core.api("POST", "/folders/$id/rescan") } }) {
                Icon(Glyphs.Sync, stringResource(R.string.rescan))
            }
            Box {
                IconButton(onClick = { menu = true }) { Icon(Glyphs.More, stringResource(R.string.more_actions)) }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(if (paused) R.string.folder_resume else R.string.folder_pause)) },
                        leadingIcon = { Icon(if (paused) Glyphs.Sync else Glyphs.Pause, null) },
                        onClick = {
                            menu = false
                            act {
                                core.api("POST", "/folders/$id/" + if (paused) "resume" else "pause")
                                withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                            }
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.folder_remove)) },
                        leadingIcon = { Icon(Glyphs.Close, null) },
                        onClick = { menu = false; removing = true },
                    )
                }
            }
        },
    ) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (f == null) return@LazyColumn
            item {
                Group {
                    val tone = folderTone(f)
                    Item(
                        folderState(f).replaceFirstChar { it.uppercase() },
                        listOf(label("type_", f.optString("type")).replaceFirstChar { it.uppercase() }, prettyPath(f.optString("path")))
                            .joinToString("\n"),
                        icon = { Badge(tone.glyph(), tone) },
                    )
                    val local = f.optInt("receiveOnlyChanges")
                    if (local > 0) Note(pluralStringResource(R.plurals.local_changes, local, local))
                    val held = f.optInt("heldFiles")
                    if (held > 0) {
                        val limitSize = f.optLong("sizeLimit")
                        Note(
                            if (limitSize > 0) pluralStringResource(R.plurals.held_files, held, held, size(limitSize))
                            else pluralStringResource(R.plurals.held_files_peer, held, held),
                            Tone.ATTENTION.color(),
                        )
                    }
                }
            }
            if (devices != null) {
                item {
                    Group(stringResource(R.string.folder_shared_with)) {
                        val shared = f.optJSONArray("devices").strings()
                        if (shared.isEmpty()) Note(stringResource(R.string.folder_shared_none))
                        shared.forEach { sid ->
                            val d = devices.firstOrNull { it.optString("id") == sid }
                            val remove = @Composable {
                                IconButton(onClick = { unsharing = sid }) { Icon(Glyphs.Close, stringResource(R.string.unshare)) }
                            }
                            if (d != null) DeviceItem(d, onClick = { nav.open("device/$sid") }, trailing = remove)
                            else Item(sid.take(7), stringResource(R.string.unknown_device).replaceFirstChar { it.uppercase() },
                                icon = { Badge(Glyphs.Devices, Tone.IDLE) }, trailing = remove)
                        }
                        if (devices.any { it.optString("id") !in shared }) {
                            Item(stringResource(R.string.share_with_device), icon = { Badge(Glyphs.Add, Tone.IDLE) }, onClick = { sharing = true })
                        }
                    }
                }
            }
            val deletions = f.optInt("pendingDeletions")
            if (deletions > 0) {
                item {
                    Group(label("problem_", "mass-deletion")) {
                        Note(pluralStringResource(R.plurals.folder_deletions, deletions, deletions))
                        Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
                            TextButton(onClick = { act { core.api("POST", "/folders/$id/confirm-deletions") } }) {
                                Text(stringResource(R.string.folder_deletions_confirm))
                            }
                        }
                    }
                }
            }
            if (!conflicts.isNullOrEmpty()) {
                item { SectionTitle(stringResource(R.string.conflicts_title)) }
                conflicts.forEach { c ->
                    item {
                        ConflictCard(c) { keep ->
                            scope.launch {
                                runCatching {
                                    JSONObject(core.api("POST", "/conflicts/resolve", JSONObject()
                                        .put("folder", id).put("name", c.optString("name")).put("keep", keep)))
                                }.onSuccess { chrome.say(res.getString(R.string.kept, it.optString("kept"))) }
                                    .onFailure { chrome.say(friendly(ctx, it)) }
                                tick++
                            }
                        }
                    }
                }
            }
            val errors = f.optJSONArray("errors")?.objects().orEmpty()
            if (errors.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.errors_title)) {
                        errors.forEach { e ->
                            Item(
                                e.optString("name"),
                                listOfNotNull(e.optString("message"), ago(e.optString("time"))).joinToString(" · "),
                                supportingColor = MaterialTheme.colorScheme.error,
                            )
                        }
                    }
                }
            }
            if (backup != null) item { Backup(backup) }
            if (f.optString("type") != "vault") {
                item {
                    Group {
                        NetworkPolicyItem(f.optString("network") == "wifi-only", f.optLong("mobileMaxFileSize")) { w, m ->
                            act {
                                core.api("POST", "/folders/$id/network", JSONObject()
                                    .put("network", if (w) "wifi-only" else "any").put("mobileMaxFileSize", m))
                                withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                            }
                        }
                    }
                }
            }
            item {
                Group {
                    Note(stringResource(R.string.folder_remove_note))
                    Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
                        TextButton(
                            onClick = { removing = true },
                            colors = ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.error),
                        ) { Text(stringResource(R.string.folder_remove)) }
                    }
                }
            }
            val files = page?.optJSONArray("files")?.objects().orEmpty()
            if (files.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.files_title)) {
                        files.forEach { FileItem(it) }
                        if (page?.optString("next").orEmpty().isNotEmpty() && limit < 1000) {
                            Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.Center) {
                                TextButton(onClick = { limit += 100 }) { Text(stringResource(R.string.more)) }
                            }
                        }
                    }
                }
            }
        }
    }
    unsharing?.let { sid ->
        val who = deviceName(devices?.firstOrNull { it.optString("id") == sid }, sid)
        val title = f?.let { folderTitle(it) } ?: id
        val done = stringResource(R.string.unshared_done, title, who)
        ConfirmDialog(
            stringResource(R.string.unshare_title, title, who),
            stringResource(R.string.unshare_text, who),
            stringResource(R.string.unshare_confirm),
            onConfirm = { act(done) { core.api("DELETE", "/folders/$id/devices/$sid") } },
            onDismiss = { unsharing = null },
        )
    }
    if (sharing && f != null && devices != null) {
        val shared = f.optJSONArray("devices").strings()
        val title = folderTitle(f)
        PickDialog(stringResource(R.string.share_pick_folder_title, title), onDismiss = { sharing = false }) {
            devices.filter { it.optString("id") !in shared }.forEach { d ->
                val done = stringResource(R.string.shared_done, title, deviceName(d))
                DeviceItem(d, onClick = {
                    sharing = false
                    act(done) {
                        core.api("POST", "/folders/$id/devices", JSONObject().put("device", d.optString("id")))
                    }
                })
            }
        }
    }
    if (removing) {
        AlertDialog(
            onDismissRequest = { removing = false },
            title = { Text(stringResource(R.string.folder_remove_title)) },
            text = { Text(stringResource(R.string.folder_remove_text)) },
            confirmButton = {
                TextButton(onClick = {
                    removing = false
                    scope.launch {
                        runCatching {
                            core.api("DELETE", "/folders/$id")
                            withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                        }.onSuccess { nav.back() }.onFailure { chrome.say(friendly(ctx, it)) }
                    }
                }, colors = ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.error)) {
                    Text(stringResource(R.string.folder_remove_confirm))
                }
            },
            dismissButton = { TextButton(onClick = { removing = false }) { Text(stringResource(R.string.cancel)) } },
        )
    }
}

/** Where the folder's files are kept besides this phone, as one bar and its legend. */
@Composable
private fun Backup(b: JSONObject) {
    val total = b.optInt("files")
    val trusted = b.optInt("onTrusted")
    val nodes = b.optInt("onNodesOnly")
    val nowhere = b.optInt("nowhere")
    val good = MaterialTheme.colorScheme.primary
    val mid = MaterialTheme.colorScheme.tertiary
    val bad = MaterialTheme.colorScheme.error
    val track = MaterialTheme.colorScheme.surfaceContainerHighest
    Group(stringResource(R.string.backup_title)) {
        Column(Modifier.padding(horizontal = 16.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(
                pluralStringResource(
                    if (nowhere == 0 && total > 0) R.plurals.backup_all else R.plurals.backup_files,
                    total, total, size(b.optLong("bytes")),
                ),
                style = MaterialTheme.typography.bodyLarge,
            )
            Canvas(Modifier.fillMaxWidth().height(10.dp).clip(RoundedCornerShape(5.dp))) {
                drawRect(track)
                if (total > 0) {
                    var x = 0f
                    for ((n, color) in listOf(trusted to good, nodes to mid, nowhere to bad)) {
                        val w = size.width * n / total
                        drawRect(color, Offset(x, 0f), Size(w, size.height))
                        x += w
                    }
                }
            }
            Legend(good, pluralStringResource(R.plurals.backup_trusted, trusted, trusted))
            if (nodes > 0) Legend(mid, pluralStringResource(R.plurals.backup_nodes_only, nodes, nodes))
            if (nowhere > 0) Legend(bad, pluralStringResource(R.plurals.backup_nowhere, nowhere, nowhere, size(b.optLong("nowhereBytes"))))
        }
    }
}

@Composable
private fun Legend(color: Color, text: String) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Canvas(Modifier.size(10.dp).clip(CircleShape)) { drawRect(color) }
        Spacer(Modifier.size(10.dp))
        Text(text, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** A conflict copy and the file it conflicts with, and the three choices. */
@Composable
private fun ConflictCard(c: JSONObject, onKeep: (String) -> Unit) {
    val unknown = stringResource(R.string.unknown_device)
    Group {
        Item(
            c.optString("original"),
            stringResource(R.string.conflict_text),
            icon = { Badge(Glyphs.Warning, Tone.BAD) },
        )
        Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                if (c.optBoolean("originalExists")) {
                    stringResource(R.string.conflict_original, size(c.optLong("originalSize")),
                        date(c.optString("originalModified")), c.optString("originalBy").ifEmpty { unknown })
                } else {
                    stringResource(R.string.conflict_original_gone)
                },
                style = MaterialTheme.typography.bodyMedium,
            )
            Text(
                stringResource(R.string.conflict_copy, size(c.optLong("size")), date(c.optString("modified")),
                    c.optString("by").ifEmpty { unknown }),
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
            TextButton(onClick = { onKeep("original") }) { Text(stringResource(R.string.keep_original)) }
            TextButton(onClick = { onKeep("conflict") }) { Text(stringResource(R.string.keep_conflict)) }
            TextButton(onClick = { onKeep("both") }) { Text(stringResource(R.string.keep_both)) }
        }
    }
}

/** A file with « sauvegardée sur N appareils », untrusted nodes apart (SPEC.md §10). */
@Composable
private fun FileItem(file: JSONObject) {
    val trusted = file.optJSONArray("trusted")?.length() ?: 0
    val nodes = file.optJSONArray("untrusted")?.length() ?: 0
    val total = trusted + nodes
    val text = when {
        total == 0 -> stringResource(R.string.saved_nowhere)
        nodes == 0 -> pluralStringResource(R.plurals.saved_on, total, total)
        else -> pluralStringResource(R.plurals.saved_on, total, total) + " " +
            pluralStringResource(R.plurals.saved_nodes, nodes, nodes)
    }
    Item(
        file.optString("name"),
        text,
        supportingColor = if (total == 0) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
    )
}
