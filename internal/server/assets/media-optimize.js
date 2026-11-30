/* Flitnix Consent-Based Mobile Media Optimization
 *
 * Original Quality ("original") is ALWAYS the strict default and performs zero work.
 * Opt-in presets ("smaller_jpeg", "resize_1920") run in-browser Canvas conversion
 * only for supported images, never modifying originals, and clearly warn about
 * quality loss, EXIF stripping, and browser video transcoding limitations.
 */
(function (root) {
  "use strict";

  var PRESET_ORIGINAL = "original";
  var PRESET_SMALLER_JPEG = "smaller_jpeg";
  var PRESET_RESIZE_1920 = "resize_1920";

  function normalizePreset(raw) {
    var v = String(raw || "").trim().toLowerCase();
    if (v === PRESET_SMALLER_JPEG) return PRESET_SMALLER_JPEG;
    if (v === PRESET_RESIZE_1920) return PRESET_RESIZE_1920;
    return PRESET_ORIGINAL;
  }

  function isImageFile(file) {
    if (!file) return false;
    var t = String(file.type || "").toLowerCase();
    if (t.indexOf("image/") === 0) return true;
    var name = String(file.name || "").toLowerCase();
    return /\.(jpe?g|png|webp|gif|bmp|heic|heif)$/.test(name);
  }

  function isVideoFile(file) {
    if (!file) return false;
    var t = String(file.type || "").toLowerCase();
    if (t.indexOf("video/") === 0) return true;
    var name = String(file.name || "").toLowerCase();
    return /\.(mp4|mov|m4v|mkv|webm|avi|3gp)$/.test(name);
  }

  function describePreset(rawPreset) {
    var preset = normalizePreset(rawPreset);
    if (preset === PRESET_ORIGINAL) {
      return {
        preset: preset,
        outputFormat: "Original",
        outputResolution: "Original",
        qualityWarning: "",
        metadataWarning: "",
        videoNote: ""
      };
    }
    if (preset === PRESET_RESIZE_1920) {
      return {
        preset: preset,
        outputFormat: "JPEG (Quality 85)",
        outputResolution: "Max 1920px longest edge",
        qualityWarning: "Lossy JPEG re-encoding and resizing may reduce fine detail.",
        metadataWarning: "EXIF camera and GPS metadata are removed by browser Canvas encoding.",
        videoNote: "Videos are kept in Original Quality (mobile browsers cannot transcode video in-page)."
      };
    }
    return {
      preset: preset,
      outputFormat: "JPEG (Quality 82)",
      outputResolution: "Original dimensions",
      qualityWarning: "Lossy JPEG compression may reduce fine image detail.",
      metadataWarning: "EXIF camera and GPS metadata are removed by browser Canvas encoding.",
      videoNote: "Videos are kept in Original Quality (mobile browsers cannot transcode video in-page)."
    };
  }

  function jpegName(origName) {
    var s = String(origName || "image");
    var idx = s.lastIndexOf(".");
    var stem = idx > 0 ? s.slice(0, idx) : s;
    return stem + ".jpg";
  }

  function convertImageFile(file, preset) {
    return new Promise(function (resolve) {
      if (typeof document === "undefined" || typeof URL === "undefined" || typeof Image === "undefined") {
        resolve({ file: file, converted: false, retainedOriginal: true, note: "Browser Canvas unavailable; kept Original Quality." });
        return;
      }
      var objUrl = URL.createObjectURL(file);
      var img = new Image();
      img.onload = function () {
        try {
          var w = img.naturalWidth || img.width || 0;
          var h = img.naturalHeight || img.height || 0;
          if (w <= 0 || h <= 0) {
            URL.revokeObjectURL(objUrl);
            resolve({ file: file, converted: false, retainedOriginal: true, note: "Unsupported image dimensions; kept Original Quality." });
            return;
          }
          var maxEdge = preset === PRESET_RESIZE_1920 ? 1920 : 0;
          var quality = preset === PRESET_RESIZE_1920 ? 0.85 : 0.82;
          var dstW = w;
          var dstH = h;
          if (maxEdge > 0 && (w > maxEdge || h > maxEdge)) {
            if (w >= h) {
              dstW = maxEdge;
              dstH = Math.max(1, Math.round((h * maxEdge) / w));
            } else {
              dstH = maxEdge;
              dstW = Math.max(1, Math.round((w * maxEdge) / h));
            }
          }
          var canvas = document.createElement("canvas");
          canvas.width = dstW;
          canvas.height = dstH;
          var ctx = canvas.getContext("2d");
          if (!ctx) {
            URL.revokeObjectURL(objUrl);
            resolve({ file: file, converted: false, retainedOriginal: true, note: "Canvas 2D unavailable; kept Original Quality." });
            return;
          }
          ctx.drawImage(img, 0, 0, dstW, dstH);
          canvas.toBlob(function (blob) {
            URL.revokeObjectURL(objUrl);
            if (!blob || blob.size <= 0 || (blob.size >= file.size && dstW === w && dstH === h && /\.jpe?g$/i.test(file.name))) {
              resolve({ file: file, converted: false, retainedOriginal: true, note: "Original file was already smaller or optimal; kept Original Quality." });
              return;
            }
            var outFile = new File([blob], jpegName(file.name), {
              type: "image/jpeg",
              lastModified: file.lastModified || Date.now()
            });
            resolve({
              file: outFile,
              converted: true,
              retainedOriginal: false,
              originalBytes: file.size,
              outputBytes: outFile.size,
              resolution: dstW + "x" + dstH
            });
          }, "image/jpeg", quality);
        } catch (err) {
          URL.revokeObjectURL(objUrl);
          resolve({ file: file, converted: false, retainedOriginal: true, note: "Image conversion failed; kept Original Quality." });
        }
      };
      img.onerror = function () {
        URL.revokeObjectURL(objUrl);
        resolve({ file: file, converted: false, retainedOriginal: true, note: "Browser could not decode format (e.g. HEIC on non-Safari); kept Original Quality." });
      };
      img.src = objUrl;
    });
  }

  function prepareFiles(fileList, rawPreset) {
    var files = Array.prototype.slice.call(fileList || []);
    var preset = normalizePreset(rawPreset);
    if (preset === PRESET_ORIGINAL) {
      return Promise.resolve({
        preset: PRESET_ORIGINAL,
        files: files,
        convertedCount: 0,
        savedBytes: 0,
        notes: []
      });
    }
    var tasks = files.map(function (f) {
      if (isImageFile(f)) {
        return convertImageFile(f, preset);
      }
      if (isVideoFile(f)) {
        return Promise.resolve({
          file: f,
          converted: false,
          retainedOriginal: true,
          note: f.name + ": mobile browsers cannot transcode video in-page; kept Original Quality."
        });
      }
      return Promise.resolve({ file: f, converted: false, retainedOriginal: true, note: "" });
    });
    return Promise.all(tasks).then(function (results) {
      var outFiles = [];
      var convertedCount = 0;
      var savedBytes = 0;
      var notes = [];
      results.forEach(function (r) {
        outFiles.push(r.file);
        if (r.converted) {
          convertedCount += 1;
          if (r.originalBytes > r.outputBytes) {
            savedBytes += (r.originalBytes - r.outputBytes);
          }
        }
        if (r.note) notes.push(r.note);
      });
      return {
        preset: preset,
        files: outFiles,
        convertedCount: convertedCount,
        savedBytes: savedBytes,
        notes: notes
      };
    });
  }

  root.FlitnixMediaOptimize = {
    PRESET_ORIGINAL: PRESET_ORIGINAL,
    PRESET_SMALLER_JPEG: PRESET_SMALLER_JPEG,
    PRESET_RESIZE_1920: PRESET_RESIZE_1920,
    normalizePreset: normalizePreset,
    describePreset: describePreset,
    prepareFiles: prepareFiles
  };
})(typeof window !== "undefined" ? window : globalThis);
