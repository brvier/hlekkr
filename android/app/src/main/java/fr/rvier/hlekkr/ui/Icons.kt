package fr.rvier.hlekkr.ui

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathBuilder
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.unit.dp

/**
 * The app's icons: drawn here, on a 24-unit grid with 2-unit round strokes,
 * so that they form one family and need no icon library. Tinted by Icon.
 */
object Glyphs {
    val Status by lazy { icon { circle(12f, 12f, 9f); moveTo(8f, 12.5f); lineTo(11f, 15.5f); lineTo(16.5f, 9.5f) } }
    val Folder by lazy {
        icon {
            moveTo(3.5f, 7f); lineTo(3.5f, 18f); arcTo(1.5f, 1.5f, 0f, false, false, 5f, 19.5f)
            lineTo(19f, 19.5f); arcTo(1.5f, 1.5f, 0f, false, false, 20.5f, 18f)
            lineTo(20.5f, 9.5f); arcTo(1.5f, 1.5f, 0f, false, false, 19f, 8f)
            lineTo(12f, 8f); lineTo(10f, 5.5f); lineTo(5f, 5.5f); arcTo(1.5f, 1.5f, 0f, false, false, 3.5f, 7f); close()
        }
    }
    val Devices by lazy {
        icon {
            roundRect(2.5f, 4.5f, 13f, 9f, 1.5f)
            moveTo(9f, 13.5f); lineTo(9f, 17.5f); moveTo(6f, 17.5f); lineTo(12f, 17.5f)
            roundRect(17f, 8f, 4.5f, 11.5f, 1.2f)
        }
    }
    val Settings by lazy {
        icon {
            moveTo(4f, 7f); lineTo(7f, 7f); moveTo(11f, 7f); lineTo(20f, 7f); circle(9f, 7f, 2f)
            moveTo(4f, 12f); lineTo(13f, 12f); moveTo(17f, 12f); lineTo(20f, 12f); circle(15f, 12f, 2f)
            moveTo(4f, 17f); lineTo(5f, 17f); moveTo(9f, 17f); lineTo(20f, 17f); circle(7f, 17f, 2f)
        }
    }
    val Back by lazy { icon { moveTo(19f, 12f); lineTo(5f, 12f); moveTo(11f, 6f); lineTo(5f, 12f); lineTo(11f, 18f) } }
    val Add by lazy { icon { moveTo(12f, 5f); lineTo(12f, 19f); moveTo(5f, 12f); lineTo(19f, 12f) } }
    val Close by lazy { icon { moveTo(6f, 6f); lineTo(18f, 18f); moveTo(18f, 6f); lineTo(6f, 18f) } }
    val Check by lazy { icon { moveTo(5f, 12.5f); lineTo(10f, 17.5f); lineTo(19f, 7f) } }
    val Chevron by lazy { icon { moveTo(9.5f, 5.5f); lineTo(16f, 12f); lineTo(9.5f, 18.5f) } }
    val Scan by lazy {
        icon {
            moveTo(4f, 9f); lineTo(4f, 6f); arcTo(2f, 2f, 0f, false, true, 6f, 4f); lineTo(9f, 4f)
            moveTo(15f, 4f); lineTo(18f, 4f); arcTo(2f, 2f, 0f, false, true, 20f, 6f); lineTo(20f, 9f)
            moveTo(20f, 15f); lineTo(20f, 18f); arcTo(2f, 2f, 0f, false, true, 18f, 20f); lineTo(15f, 20f)
            moveTo(9f, 20f); lineTo(6f, 20f); arcTo(2f, 2f, 0f, false, true, 4f, 18f); lineTo(4f, 15f)
            moveTo(7.5f, 12f); lineTo(16.5f, 12f)
        }
    }
    val Code by lazy {
        icon {
            roundRect(4f, 4f, 6f, 6f, 1f); roundRect(14f, 4f, 6f, 6f, 1f); roundRect(4f, 14f, 6f, 6f, 1f)
            moveTo(14f, 14f); lineTo(16f, 14f); moveTo(19f, 14f); lineTo(20f, 14f)
            moveTo(14f, 17f); lineTo(14f, 20f); moveTo(17f, 17f); lineTo(20f, 17f); lineTo(20f, 20f); lineTo(17f, 20f)
        }
    }
    val Camera by lazy {
        icon {
            roundRect(3f, 7f, 18f, 12.5f, 2f)
            moveTo(8.5f, 7f); lineTo(10f, 4.5f); lineTo(14f, 4.5f); lineTo(15.5f, 7f)
            circle(12f, 13.25f, 3.5f)
        }
    }
    val Sync by lazy {
        icon {
            moveTo(19f, 12f); arcTo(7f, 7f, 0f, true, true, 16.95f, 7.05f)
            moveTo(18f, 3.5f); lineTo(18f, 7.5f); lineTo(14f, 7.5f)
        }
    }
    val Warning by lazy {
        icon(dot = 12f to 17f) {
            moveTo(12f, 3.5f); lineTo(21.5f, 20f); lineTo(2.5f, 20f); close()
            moveTo(12f, 9.5f); lineTo(12f, 14f)
        }
    }
    val Error by lazy { icon(dot = 12f to 16.5f) { circle(12f, 12f, 9f); moveTo(12f, 7.5f); lineTo(12f, 13f) } }
    val Offline by lazy { icon { circle(12f, 12f, 9f); moveTo(8f, 12f); lineTo(16f, 12f) } }
    val Network by lazy {
        icon(dot = 12f to 18.5f) {
            moveTo(3f, 9.5f); arcTo(13f, 13f, 0f, false, true, 21f, 9.5f)
            moveTo(6.2f, 12.8f); arcTo(8.5f, 8.5f, 0f, false, true, 17.8f, 12.8f)
            moveTo(9.2f, 15.8f); arcTo(4f, 4f, 0f, false, true, 14.8f, 15.8f)
        }
    }
    val Lock by lazy {
        icon {
            roundRect(5f, 10.5f, 14f, 10f, 2f)
            moveTo(8f, 10.5f); lineTo(8f, 8f); arcTo(4f, 4f, 0f, false, true, 16f, 8f); lineTo(16f, 10.5f)
        }
    }
    val Copy by lazy {
        icon {
            roundRect(8.5f, 8.5f, 11.5f, 11.5f, 2f)
            moveTo(15.5f, 8.5f); lineTo(15.5f, 6f); arcTo(2f, 2f, 0f, false, false, 13.5f, 4f)
            lineTo(6f, 4f); arcTo(2f, 2f, 0f, false, false, 4f, 6f); lineTo(4f, 13.5f)
            arcTo(2f, 2f, 0f, false, false, 6f, 15.5f); lineTo(8.5f, 15.5f)
        }
    }
    val Paste by lazy {
        icon {
            roundRect(5f, 5f, 14f, 16f, 2f)
            roundRect(9f, 3f, 6f, 3.5f, 1f)
            moveTo(8.5f, 12f); lineTo(15.5f, 12f); moveTo(8.5f, 16f); lineTo(13f, 16f)
        }
    }
    val Pause by lazy { icon { moveTo(9f, 6f); lineTo(9f, 18f); moveTo(15f, 6f); lineTo(15f, 18f) } }
    val Restore by lazy {
        icon {
            moveTo(5f, 12f); arcTo(7f, 7f, 0f, true, false, 7.05f, 7.05f)
            moveTo(6f, 3.5f); lineTo(6f, 7.5f); lineTo(10f, 7.5f)
            moveTo(12f, 8.5f); lineTo(12f, 12f); lineTo(14.5f, 14f)
        }
    }
    val Sheet by lazy {
        icon {
            roundRect(5.5f, 3f, 13f, 18f, 2f)
            moveTo(9f, 8f); lineTo(15f, 8f); moveTo(9f, 12f); lineTo(15f, 12f); moveTo(9f, 16f); lineTo(12f, 16f)
        }
    }
    val Info by lazy { icon(dot = 12f to 7.75f) { circle(12f, 12f, 9f); moveTo(12f, 11f); lineTo(12f, 16.5f) } }
    val More by lazy {
        ImageVector.Builder("more", 24.dp, 24.dp, 24f, 24f).apply {
            for (y in listOf(5f, 12f, 19f)) path(fill = SolidColor(Color.Black)) { circle(12f, y, 1.6f) }
        }.build()
    }
}

/** A stroked icon on the 24-unit grid, with a filled dot if given (the point of "!" and "i"). */
private fun icon(dot: Pair<Float, Float>? = null, draw: PathBuilder.() -> Unit): ImageVector =
    ImageVector.Builder("glyph", 24.dp, 24.dp, 24f, 24f).apply {
        path(
            fill = null,
            stroke = SolidColor(Color.Black),
            strokeLineWidth = 2f,
            strokeLineCap = StrokeCap.Round,
            strokeLineJoin = StrokeJoin.Round,
            pathBuilder = draw,
        )
        if (dot != null) path(fill = SolidColor(Color.Black)) { circle(dot.first, dot.second, 1.25f) }
    }.build()

private fun PathBuilder.circle(cx: Float, cy: Float, r: Float) {
    moveTo(cx - r, cy)
    arcTo(r, r, 0f, true, true, cx + r, cy)
    arcTo(r, r, 0f, true, true, cx - r, cy)
    close()
}

private fun PathBuilder.roundRect(x: Float, y: Float, w: Float, h: Float, r: Float) {
    moveTo(x + r, y)
    lineTo(x + w - r, y); arcTo(r, r, 0f, false, true, x + w, y + r)
    lineTo(x + w, y + h - r); arcTo(r, r, 0f, false, true, x + w - r, y + h)
    lineTo(x + r, y + h); arcTo(r, r, 0f, false, true, x, y + h - r)
    lineTo(x, y + r); arcTo(r, r, 0f, false, true, x + r, y)
    close()
}
