import Backdrop from "@mui/material/Backdrop";
import Box from "@mui/material/Box";
import CircularProgress from "@mui/material/CircularProgress";
import Typography from "@mui/material/Typography";

const LazyOverlayFallback = ({ label }: { label: string }) => (
  <Backdrop
    open
    role="status"
    aria-live="polite"
    sx={{
      zIndex: (theme) => theme.zIndex.modal + 1,
      backgroundColor: (theme) =>
        theme.palette.mode === "dark"
          ? "rgba(0, 0, 0, 0.72)"
          : "rgba(255, 255, 255, 0.78)",
    }}
  >
    <Box sx={{ display: "flex", alignItems: "center", gap: 1.5 }}>
      <CircularProgress size={24} />
      <Typography color="text.primary">{label}</Typography>
    </Box>
  </Backdrop>
);

export default LazyOverlayFallback;
