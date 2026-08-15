use numpy::{PyArray2, PyArrayMethods, PyReadonlyArray1, PyReadonlyArray2};
use pyo3::prelude::*;

fn contains_sorted(row: &[i32], item: i32) -> bool {
    row.binary_search(&item).is_ok()
}

#[pyfunction]
fn collision_mask<'py>(
    py: Python<'py>,
    negatives: PyReadonlyArray2<'py, i64>,
    users: PyReadonlyArray1<'py, i64>,
    indptr: PyReadonlyArray1<'py, i64>,
    indices: PyReadonlyArray1<'py, i32>,
) -> Bound<'py, PyArray2<bool>> {
    let negatives = negatives.as_array();
    let users = users.as_array();
    let indptr = indptr.as_array();
    let indices = indices.as_array();

    let (rows, cols) = negatives.dim();
    let out = PyArray2::<bool>::zeros_bound(py, [rows, cols], false);
    let mut out_rw = out.readwrite();
    let mut out_view = out_rw.as_array_mut();

    for row_idx in 0..rows {
        let u = users[row_idx] as usize;
        let left = indptr[u] as usize;
        let right = indptr[u + 1] as usize;
        let row = &indices.as_slice().unwrap()[left..right];
        if row.is_empty() {
            continue;
        }
        for col_idx in 0..cols {
            let item = negatives[(row_idx, col_idx)] as i32;
            out_view[(row_idx, col_idx)] = contains_sorted(row, item);
        }
    }

    out
}

#[pymodule]
fn rust_sampler(m: &Bound<'_, PyModule>) -> PyResult<()> {
    m.add_function(wrap_pyfunction!(collision_mask, m)?)?;
    Ok(())
}
