package fr.rvier.hlekkr.ui

import android.Manifest
import android.content.pm.PackageManager
import android.util.Log
import android.util.Size
import androidx.camera.core.CameraSelector
import androidx.camera.core.ImageAnalysis
import androidx.camera.core.ImageProxy
import androidx.camera.core.Preview
import androidx.camera.core.resolutionselector.ResolutionSelector
import androidx.camera.core.resolutionselector.ResolutionStrategy
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.view.PreviewView
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size as GSize
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.LifecycleResumeEffect
import androidx.lifecycle.compose.LocalLifecycleOwner
import com.google.zxing.BarcodeFormat
import com.google.zxing.BinaryBitmap
import com.google.zxing.DecodeHintType
import com.google.zxing.LuminanceSource
import com.google.zxing.PlanarYUVLuminanceSource
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.qrcode.QRCodeReader
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.TAG
import org.json.JSONArray
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

/** A QR code from the core: one string of 0 and 1 per row, quiet zone included. */
@Composable
fun QrCode(rows: JSONArray, description: String, modifier: Modifier = Modifier) {
    val lines = remember(rows) { rows.strings() }
    Box(
        modifier.aspectRatio(1f).clip(RoundedCornerShape(24.dp)).background(Color.White)
            .semantics { contentDescription = description },
    ) {
        Canvas(Modifier.fillMaxSize().padding(4.dp)) {
            val cell = size.width / lines.size
            for ((y, row) in lines.withIndex()) {
                for ((x, c) in row.withIndex()) {
                    if (c == '1') drawRect(Color.Black, Offset(x * cell, y * cell), GSize(cell + 0.5f, cell + 0.5f))
                }
            }
        }
    }
}

/**
 * The camera preview with a viewfinder, reading QR codes. [onCode] gets
 * each code read, once per code: the caller decides whether it is the one.
 */
@Composable
fun QrScanner(onCode: (String) -> Unit, modifier: Modifier = Modifier) {
    val owner = LocalLifecycleOwner.current
    val callback = rememberUpdatedState(onCode)
    val last = remember { AtomicReference<String?>(null) }
    val executor = remember { Executors.newSingleThreadExecutor() }
    val closed = remember { AtomicBoolean() }
    val provider = remember { AtomicReference<ProcessCameraProvider?>() }
    DisposableEffect(Unit) {
        onDispose {
            closed.set(true)
            provider.get()?.unbindAll()
            executor.shutdown()
        }
    }
    Box(modifier.aspectRatio(1f).clip(RoundedCornerShape(28.dp)).background(Color.Black)) {
        AndroidView(modifier = Modifier.fillMaxSize(), factory = { ctx ->
            // A TextureView, so that the rounded corners clip it.
            val view = PreviewView(ctx).apply {
                implementationMode = PreviewView.ImplementationMode.COMPATIBLE
                scaleType = PreviewView.ScaleType.FILL_CENTER
            }
            val future = ProcessCameraProvider.getInstance(ctx)
            future.addListener({
                // The provider may take a second to come: attached then to a
                // scanner already closed, the camera would stay on.
                if (closed.get()) return@addListener
                val preview = Preview.Builder().build().also { it.setSurfaceProvider(view.surfaceProvider) }
                // The pairing codes are dense (addresses and a token): the
                // default 640×480 is too coarse to read them from a screen.
                val analysis = ImageAnalysis.Builder()
                    .setResolutionSelector(
                        ResolutionSelector.Builder().setResolutionStrategy(
                            ResolutionStrategy(Size(1600, 1200), ResolutionStrategy.FALLBACK_RULE_CLOSEST_LOWER_THEN_HIGHER)
                        ).build()
                    )
                    .setBackpressureStrategy(ImageAnalysis.STRATEGY_KEEP_ONLY_LATEST)
                    .build()
                val reader = QRCodeReader()
                analysis.setAnalyzer(executor) { image ->
                    val text = decode(reader, image)
                    image.close()
                    if (text != null && last.getAndSet(text) != text) view.post { callback.value(text) }
                }
                // No camera, or taken by another app: the preview stays black.
                runCatching {
                    val p = future.get()
                    provider.set(p)
                    p.unbindAll()
                    p.bindToLifecycle(owner, CameraSelector.DEFAULT_BACK_CAMERA, preview, analysis)
                }.onFailure { Log.w(TAG, "camera: ${it.message}") }
            }, ContextCompat.getMainExecutor(ctx))
            view
        })
        Viewfinder()
    }
}

/**
 * Shows [content] once the camera is allowed: asks at once, and otherwise
 * explains, with a button that asks again or opens the system settings.
 */
@Composable
fun WithCamera(content: @Composable () -> Unit) {
    val ctx = LocalContext.current
    var granted by remember { mutableStateOf<Boolean?>(null) }
    var asked by rememberSaveable { mutableStateOf(false) }
    val ask = rememberAsk(Manifest.permission.CAMERA)
    // Read again after Android's question, and back from the settings.
    LifecycleResumeEffect(Unit) {
        granted = ContextCompat.checkSelfPermission(ctx, Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED
        if (granted == false && !asked) {
            asked = true
            ask(false)
        }
        onPauseOrDispose {}
    }
    if (granted == null) return
    if (granted == true) {
        content()
        return
    }
    Group {
        Item(
            stringResource(R.string.camera_needed),
            stringResource(R.string.camera_needed_text),
            icon = { Badge(Glyphs.Camera, Tone.ATTENTION) },
        )
        Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
            TextButton(onClick = { ask(true) }) { Text(stringResource(R.string.grant)) }
        }
    }
}

/** Dims all but a centered square and marks its corners. */
@Composable
private fun Viewfinder() {
    Canvas(Modifier.fillMaxSize()) {
        val side = size.minDimension * 0.78f
        val left = (size.width - side) / 2
        val top = (size.height - side) / 2
        val dim = Color.Black.copy(alpha = 0.35f)
        drawRect(dim, Offset.Zero, GSize(size.width, top))
        drawRect(dim, Offset(0f, top + side), GSize(size.width, size.height - top - side))
        drawRect(dim, Offset(0f, top), GSize(left, side))
        drawRect(dim, Offset(left + side, top), GSize(size.width - left - side, side))
        val arm = side * 0.14f
        val r = 18.dp.toPx()
        val stroke = Stroke(width = 4.dp.toPx(), cap = StrokeCap.Round)
        fun corner(x: Float, y: Float, dx: Float, dy: Float) {
            val path = Path().apply {
                moveTo(x, y + dy * arm)
                lineTo(x, y + dy * r)
                quadraticTo(x, y, x + dx * r, y)
                lineTo(x + dx * arm, y)
            }
            drawPath(path, Color.White, style = stroke)
        }
        corner(left, top, 1f, 1f)
        corner(left + side, top, -1f, 1f)
        corner(left, top + side, 1f, -1f)
        corner(left + side, top + side, -1f, -1f)
        drawRoundRect(Color.White.copy(alpha = 0.12f), Offset(left, top), GSize(side, side), CornerRadius(r, r))
    }
}

private val hints = mapOf(
    DecodeHintType.TRY_HARDER to true,
    DecodeHintType.POSSIBLE_FORMATS to listOf(BarcodeFormat.QR_CODE),
)

/** The QR code in a camera frame, dark on light or light on dark (a terminal), or null. */
private fun decode(reader: QRCodeReader, image: ImageProxy): String? {
    val plane = image.planes[0]
    val buf = plane.buffer
    val data = ByteArray(buf.remaining()).also { buf.get(it) }
    val source = PlanarYUVLuminanceSource(data, plane.rowStride, image.height, 0, 0, image.width, image.height, false)
    return read(reader, source) ?: read(reader, source.invert())
}

private fun read(reader: QRCodeReader, source: LuminanceSource): String? =
    try {
        reader.decode(BinaryBitmap(HybridBinarizer(source)), hints).text
    } catch (e: Exception) {
        null
    } finally {
        reader.reset()
    }
